import type { Page } from "@playwright/test";
import type { components } from "@opengent/sdk";

import type { Persona } from "./mockApi";
import {
  type ApiCtx,
  type RouteTable,
  createIn,
  emptyArrays,
  emptyObjects,
  fill,
  inMs,
  itemOf,
  last4,
  listProps,
  makeIdGen,
  mountRoutes,
  okItem,
  pick,
  strFields,
  table,
} from "./mockRoute";

type S = components["schemas"];
type Provider = S["ModelGatewayProvider"];
type Account = S["ModelGatewayAccount"];
type Entry = S["ModelCatalogEntry"];
type Group = S["ModelRouteGroup"];
type Revision = S["ModelRouteRevision"];
type Metrics = S["LlmUsageMetrics"];
type TenantPlugin = S["ModelGatewayTenantPlugin"];
type PlatformPlugin = S["ModelGatewayPlatformPlugin"];
type Operation = S["ModelGatewayOperation"];
type PluginKey = Provider["plugin_key"];
type Tier = "inference" | "self" | "dedicated";

type PluginState = {
  status: TenantPlugin["status"];
  status_source: TenantPlugin["status_source"];
  platform_status: TenantPlugin["platform_status"];
  tenant_default_status?: "enabled" | "disabled";
  integrity?: "verified" | "digest_mismatch";
  allow_dedicated_management?: boolean;
};

export type GatewayMockState = {
  providers: Provider[];
  accounts: Record<string, Account[]>;
  models: Record<string, Entry[]>;
  groups: Group[];
  revisions: Record<string, Revision[]>;
  writes: { key: string; body: Record<string, unknown> }[];
  responses: string[];
  llmRequests: { path: string; params: Record<string, string> }[];
  plugins: Record<PluginKey, PluginState>;
  externalReads: string[];
  operations: Operation[];
  presets: S["ModelGatewayPreset"][];
  routeCooldowns: Record<
    string,
    {
      reason: "rate_limited" | "auth";
      scope: "account" | "model";
      remainingSeconds: number;
      sunk: boolean;
    }
  >;
  routeDrainCursors: Record<string, string>;
  gatewayReachable: boolean;
  gatewayInstanceId: string;
};

const NOW = "2026-10-22T08:00:00Z";
const TS = "2026-10-25T08:00:00Z";
const STAMPS = { created_at: NOW, updated_at: NOW } as const;
const VERIFIED = ["inference", "health", "models"];
const MANAGEMENT =
  "quota.read usage.read usage.reconcile pricing.read accounts.read routes.read routes.write tokens.issue oauth".split(
    " ",
  );

type PluginMeta = {
  id: string;
  locked?: string;
  issues: string[];
  tiers?: Record<string, Tier>;
  unverified?: string[];
};

const mkTiers = (spec: string): Record<string, Tier> =>
  Object.fromEntries(spec.split(" ").map((s) => s.split(":") as [string, Tier]));

const PLUGIN_SPECS: [PluginKey, string | undefined, string, string?, string[]?][] = [
  ["opengent", undefined, ""],
  [
    "cliproxyapi",
    "v8.0.36",
    "upstream_error_text_logged unknown_model_bad_request responses_continuation_unsupported",
    "quota.read:dedicated usage.read:dedicated accounts.read:dedicated tokens.issue:dedicated oauth:dedicated",
    ["oauth"],
  ],
  [
    "new-api",
    "v1.0.0-rc.44",
    "upstream_error_text_logged messages_stream_missing_stop responses_continuation_unsupported",
    "quota.read:inference usage.read:self usage.reconcile:self pricing.read:self accounts.read:dedicated routes.read:self routes.write:dedicated tokens.issue:self",
    ["routes.write"],
  ],
  [
    "sub2api",
    "0.2.16",
    "upstream_error_text_logged optional_deployment messages_dispatch_disabled responses_continuation_unsupported",
    "quota.read:inference usage.read:inference pricing.read:inference usage.reconcile:dedicated accounts.read:dedicated routes.read:dedicated routes.write:dedicated",
    ["routes.write"],
  ],
  [
    "litellm",
    "v1.72.2",
    "optional_deployment responses_continuation_unsupported",
    "quota.read:inference pricing.read:inference",
  ],
];

const PLUGIN_META = Object.fromEntries(
  PLUGIN_SPECS.map(([key, locked, issues, tiers, unverified], i) => [
    key,
    {
      id: `mgp_0000000000000000000000000${i + 1}`,
      locked,
      issues: issues ? issues.split(" ") : [],
      tiers: tiers ? mkTiers(tiers) : undefined,
      unverified,
    },
  ]),
) as Record<PluginKey, PluginMeta>;
const PLUGIN_KEYS = PLUGIN_SPECS.map(([k]) => k);

function providerCapabilities(p: Provider, dedicatedAllowed = false) {
  const native = p.plugin_key === "opengent";
  const { tiers = {}, unverified = [] } = PLUGIN_META[p.plugin_key];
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
      ...VERIFIED.map((capability) => ({ capability, tier: "inference", status: "supported" })),
      ...MANAGEMENT.map((capability) => {
        const tier = tiers[capability];
        if (!tier) return { capability, status: "unsupported", reason: "not_offered" };
        if (unverified.includes(capability))
          return { capability, tier, status: "unsupported", reason: "not_verified" };
        return available.includes(tier)
          ? { capability, tier, status: "supported" }
          : { capability, tier, status: "unsupported", reason: "tier_unavailable" };
      }),
    ],
  };
}

function probeManagement(p: Provider, scope: Provider["management_scope"]) {
  Object.assign(p, {
    management_scope: scope,
    management_checked_at: TS,
    management_identity: scope === "dedicated" ? "" : "42",
    management_result:
      scope === "dedicated" || p.external_scope_ref === "42" ? "ok" : "identity_mismatch",
  });
}

const EXT_RANGE = {
  from: "2026-09-26",
  to: "2026-10-25",
  daily: [] as unknown[],
  models: [] as unknown[],
};
const actualCost = (amount: string) => [{ cost_basis: "actual", amount }];
const bMeta = (ver: string) => ({
  source: "backend_reported",
  observed_at: TS,
  backend_version: ver,
});
const extOk = (ver: string, field: string, data: Record<string, unknown>, top?: object) => ({
  ok: true,
  checked_at: TS,
  ...top,
  [field]: { ...bMeta(ver), ...data },
});
const usageRow = (
  extra: Record<string, unknown>,
  requests: number,
  input: number,
  output: number,
  total = input + output,
) => ({
  ...extra,
  requests,
  input_tokens: input,
  output_tokens: output,
  cache_read_tokens: 0,
  cache_write_tokens: 0,
  total_tokens: total,
});

const NAPI_VER = "v1.0.0-rc.44";
const NAPI_REQUESTS = table<{ request_id: string }>(
  "request_id created_at group prompt_tokens completion_tokens quota use_time_seconds is_stream",
  [
    ["20261025NAPIREQ1", "2026-10-25T07:00:00Z", "default", 700, 300, "100", 2, true],
    ["20261025NAPIREQ2", "2026-10-25T06:00:00Z", "vip", 70, 30, "15", 1, false],
  ],
  { model: "gpt-5", token_id: 5 },
);

function napiExternal(kind: string, p: Provider, requestId: string | null) {
  const self = p.management_scope === "self" && p.management_result === "ok";
  if (kind === "quota") {
    return extOk(
      NAPI_VER,
      "quota",
      { scope: "token", unit: "quota_points", unlimited: true, used: "200" },
      self
        ? {
            user_quota: {
              ...bMeta(NAPI_VER),
              scope: "balance",
              unit: "quota_points",
              unlimited: false,
              remaining: "900",
              used: "115",
            },
          }
        : undefined,
    );
  }
  if (kind === "usage") {
    return extOk(NAPI_VER, "usage", {
      unit: "quota_points",
      ...EXT_RANGE,
      total_tokens_only: true,
      totals: [usageRow({ period: "range", costs: actualCost("115") }, 2, 0, 0, 1100)],
      requests: NAPI_REQUESTS.filter((r) => !requestId || r.request_id === requestId),
    });
  }
  if (kind === "pricing") {
    return extOk(NAPI_VER, "pricing", {
      billing_scope: "user",
      multipliers: table("group value", ["default|1", "vip|1.5"], { kind: "group" }),
      models: [
        {
          model: "gpt-5",
          billing_mode: "ratio",
          model_ratio: "0.625",
          completion_ratio: "8",
          groups: ["default", "vip"],
        },
      ],
    });
  }
  return extOk(NAPI_VER, "routes", {
    groups: table("name ratio", ["default|1", "vip|1.5"]),
    models: ["gpt-5", "claude-sonnet-5"],
  });
}

const napiDiff = (kind: string, n: number, at: string, extra: Record<string, unknown>) => ({
  kind,
  backend_request_id: `20261025NAPIREQ${n}`,
  ...(kind !== "missing_in_opengent"
    ? { request_id: `req_napi_${n}`, attempt_id: `att_napi_${n}` }
    : {}),
  at,
  model: "gpt-5",
  ...extra,
});

const napiReconciliation = (from: string, to: string) =>
  extOk(
    NAPI_VER,
    "report",
    {
      unit: "quota_points",
      compared_since: `${from}T00:00:00Z`,
      compared_until: `${to}T07:58:00Z`,
      ...fill(false, "cost_compared ledger_truncated backend_truncated differences_truncated"),
      counts: {
        ledger_attempts: 4,
        backend_records: 3,
        ...fill(1, "matched token_mismatch missing_on_backend missing_in_opengent untraced"),
        ...fill(0, "cost_mismatch not_billed not_compared"),
      },
      differences: [
        napiDiff("token_mismatch", 1, `${to}T07:00:00Z`, {
          ledger: { input_tokens: 700, output_tokens: 290, cost: "0.0035" },
          backend: { input_tokens: 700, output_tokens: 300, actual_cost: "100" },
        }),
        napiDiff("missing_on_backend", 7, `${to}T06:30:00Z`, {
          ledger: { input_tokens: 10, output_tokens: 5 },
        }),
        napiDiff("missing_in_opengent", 9, `${to}T06:00:00Z`, {
          backend: { input_tokens: 70, output_tokens: 30, actual_cost: "15" },
        }),
      ],
    },
    { from, to },
  );

function reconcileRangeError(from: string, to: string): string | null {
  const day = 86_400_000;
  const today = Date.parse(new Date().toISOString().slice(0, 10));
  const [start, end] = [Date.parse(from), Date.parse(to)];
  if (Number.isNaN(end) || end > today) return "to";
  if (Number.isNaN(start) || start > end || start < today - 29 * day) return "from";
  return end - start > 6 * day ? "to" : null;
}

const CPA_EXTERNAL = {
  accounts: extOk("v8.0.36", "accounts", {
    accounts: table("id label provider type status success_requests failed_requests", [
      ["3f2a9c0d1e4b5a67", "d***@e***.com", "codex", "oauth", "active", 7, 2],
      ["9b1c7d2e3f4a5b60", "cl***ey", "claude", "api_key", "unavailable"],
    ]),
  }),
  quota: extOk("v8.0.36", "quota", {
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
  }),
  usage: extOk("v8.0.36", "usage", {
    unit: "requests",
    request_counts_only: true,
    ...EXT_RANGE,
    totals: [usageRow({ period: "since_restart", failed_requests: 2 }, 9, 0, 0, 0)],
  }),
};

const EXTERNAL = {
  quota: extOk("0.2.16", "quota", {
    scope: "key",
    unit: "usd",
    unlimited: false,
    limit: "50",
    used: "12.5",
    remaining: "37.5",
    key_status: "active",
    windows: [{ window: "5h", limit: "5", used: "1.25", remaining: "3.75" }],
  }),
  usage: extOk("0.2.16", "usage", {
    unit: "usd",
    ...EXT_RANGE,
    totals: [
      usageRow(
        {
          period: "all_time",
          costs: table("cost_basis amount", ["standard|10.5", "actual|5.25"]),
        },
        42,
        4200,
        420,
      ),
    ],
    models: [usageRow({ model: "claude-sonnet-5", costs: actualCost("0.875") }, 7, 700, 70)],
  }),
  pricing: extOk("0.2.16", "pricing", {
    billing_scope: "token",
    multipliers: table("kind value", ["group|1.5", "effective|1.2"]),
  }),
};

function pluginCatalog(key: PluginKey): Pick<TenantPlugin, "manifest" | "compatibility"> {
  const native = key === "opengent";
  const { locked, issues, tiers } = PLUGIN_META[key];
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
      ...(tiers ? { capability_tiers: tiers } : {}),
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
      known_issues: issues.map((code) => ({ code, summary: `${code} summary` })),
      verified_at: "2026-10-22",
    },
  };
}

export const nativeProvider = (over: Partial<Provider> = {}): Provider => ({
  id: "mgw_native",
  plugin_key: "opengent",
  conversion: "opengent",
  provider_kind: "native",
  name: "Anthropic 自有",
  upstream_provider: "anthropic",
  management_scope: "none",
  status: "active",
  allowed_project_ids: [],
  model_sync: "off",
  fetch_models: true,
  ...fill(
    "" as const,
    "plugin_version upstream_base_url backend_version inference_base_url inference_key_last4 management_base_url management_key_last4 external_scope_ref management_identity management_result",
  ),
  ...fill(false, "auto_disable_missing disable_on_empty_list notify_email"),
  ...STAMPS,
  ...over,
});

export const catalogEntry = (over: Partial<Entry> & Pick<Entry, "provider_id">): Entry => ({
  id: `mce_${over.provider_id}`,
  backend_model: "claude-sonnet-4-5",
  backend_route_ref: "",
  model_slug: "sonnet",
  display_name: "",
  protocols: ["anthropic"],
  source: "manual",
  enabled: true,
  ...STAMPS,
  ...over,
});

const metrics = (requests: number, failed: number, input: number, output: number): Metrics => ({
  request_count: requests,
  attempt_count: requests + failed,
  failed_count: failed,
  usage_reported_count: requests - failed,
  input_tokens: input,
  output_tokens: output,
  ...fill(0, "denied_count aborted_count cache_read_tokens cache_write_tokens"),
  avg_latency_ms: 850,
});
const ALICE = { metrics: metrics(120, 4, 300_000, 60_000), usd: "1.8", unpriced: 6 };
const BOB = { metrics: metrics(30, 1, 50_000, 10_000), usd: "0.3", unpriced: 1 };
const cost = (usd: string, unpriced: number): S["LlmUsageCost"] => ({
  estimated: [{ currency: "USD", amount: usd, request_count: 100 }],
  unpriced_request_count: unpriced,
});

const REQUESTS: S["LlmUsageRequest"][] = table<S["LlmUsageRequest"]>(
  "request_id occurred_at user_id member_label app client_protocol requested_model usage_status status error_class",
  [
    "lrq_1|2026-10-23T02:15:04Z|usr_1|Alice Zhang <alice@example.com>|claude_code|anthropic|sonnet|complete|succeeded|none",
    "lrq_2|2026-10-23T01:00:00Z|usr_2|Bob Li <bob@example.com>|codex|responses|gpt-5-codex|unknown|failed|upstream_http",
  ],
  { project_id: "prj_web", project_label: "Web", protocol_path: "model_gateway" },
).map((r, i) =>
  i === 0
    ? {
        ...r,
        served_model: "claude-sonnet-4-5",
        input_tokens: 1200,
        output_tokens: 640,
        cache_read_tokens: 48000,
        cost_usd: "0.0276",
        tokens_per_second: 71.1,
        first_byte_ms: 820,
        latency_ms: 9820,
        status_code: 200,
      }
    : { ...r, latency_ms: 430, status_code: 502 },
);

const ARK_CODING = {
  chat_base_url: "https://ark.cn-beijing.volces.com/api/coding/v3",
  responses_base_url: "https://ark.cn-beijing.volces.com/api/coding/v3",
  anthropic_base_url: "https://ark.cn-beijing.volces.com/api/coding",
  fetch_models: false,
  recommended_models: ["ark-code-latest", "doubao-seed-2.1-pro"],
};

const PRESET_EXTRAS: Partial<S["ModelGatewayPreset"]>[] = [
  { anthropic_base_url: "https://api.anthropic.com" },
  {
    short_name: "火山方舟",
    ...ARK_CODING,
    region_label: "plan",
    regions: [
      { id: "coding", name: "Coding Plan", ...ARK_CODING },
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
    chat_base_url: "https://openrouter.ai/api/v1",
    anthropic_base_url: "https://openrouter.ai/api",
  },
];

const DEFAULT_PRESETS: S["ModelGatewayPreset"][] = table<S["ModelGatewayPreset"]>(
  "id name category upstream_provider base_api note website_url keys_url",
  [
    "anthropic|Anthropic|vendor|anthropic|anthropic|Claude Messages API|https://console.anthropic.com|https://console.anthropic.com/settings/keys",
    "volcengine|Volcengine Ark|vendor|openai_compatible|chat|Coding Plan · Pay as you go|https://www.volcengine.com/docs/82379/1925114|https://ark.volcengine.com/region:cn-beijing/apikey",
    "openrouter|OpenRouter|relay|openai_compatible|chat|Multi-vendor aggregator|https://openrouter.ai|https://openrouter.ai/keys",
  ],
  { fetch_models: true },
).map((p, i) => ({ ...p, ...PRESET_EXTRAS[i] }));

const RESET_MAX: Record<string, number> = {
  ...fill(64, "expected_revision_id expected_gateway_instance_id member_id account_id provider_id"),
  backend_model: 256,
  protocol: 32,
};
const RESET_FIELDS = new Set([...Object.keys(RESET_MAX), "reset_drain", "drain_only"]);

type HealthMember = S["ModelRouteGroupHealth"]["members"][number];
type HealthAccount = HealthMember["accounts"][number];

function healthAccount(
  a: Account,
  reach: boolean,
  cd?: GatewayMockState["routeCooldowns"][string],
): HealthAccount {
  return {
    account_id: a.id,
    account_label: a.account_label,
    account_status: a.status,
    status: !reach ? "unknown" : a.status !== "active" ? "disabled" : cd ? "cooling" : "healthy",
    ...fill(0, "inflight queued slow_starts"),
    max_concurrency: a.limits?.max_concurrency ?? 10,
    recent_rpm: cd ? 18 : 4,
    max_rpm: a.limits?.max_rpm ?? 60,
    decayed_tokens: cd ? 42000 : 12000,
    sunk: Boolean(cd?.sunk),
    ...(reach ? { ttft_ms: 380, tps: 62.5 } : {}),
    ...(cd
      ? {
          cooldown: {
            ...pick(cd, "scope reason"),
            by: "retry-after",
            until: inMs(cd.remainingSeconds * 1000),
            remaining_seconds: cd.remainingSeconds,
            failures: 2,
          },
        }
      : {}),
  };
}

function buildGroupHealth(state: GatewayMockState, g: Group): S["ModelRouteGroupHealth"] {
  const rev = state.revisions[g.id]?.find((r) => r.id === g.published_revision_id);
  const reach = state.gatewayReachable;
  const base = {
    route_group_id: g.id,
    route_group_status: g.status,
    gateway_reachable: reach,
    checked_at: inMs(0),
  };
  if (!rev) return { ...base, published: false, strategy: g.strategy, members: [] };
  const members: HealthMember[] = rev.members.map((mem, idx) => {
    const prov = state.providers.find((p) => p.id === mem.provider_id);
    const accounts: HealthAccount[] =
      prov?.provider_kind === "external_connector"
        ? [
            {
              account_id: "",
              account_label: prov.name,
              account_status: "connection",
              status: reach ? "healthy" : "unknown",
              ...fill(0, "inflight queued max_concurrency max_rpm decayed_tokens slow_starts"),
              sunk: false,
            },
          ]
        : (state.accounts[mem.provider_id] ?? []).map((a) =>
            healthAccount(a, reach, reach ? state.routeCooldowns[a.id] : undefined),
          );
    const active = accounts.filter(
      (a) => a.account_status === "active" || a.account_status === "connection",
    );
    const cooling = active.filter((a) => a.status === "cooling").length;
    return {
      member_index: idx,
      member_id: mem.id,
      ...pick(mem, "provider_id backend_model protocol priority weight"),
      provider_name: prov?.name ?? mem.provider_id,
      provider_kind: prov?.provider_kind ?? "native",
      provider_status: prov?.status ?? "missing",
      enabled: mem.enabled !== false,
      status: !active.length
        ? "no_accounts"
        : !reach
          ? "unknown"
          : cooling === active.length
            ? "cooling"
            : cooling > 0
              ? "degraded"
              : "healthy",
      ...(reach && active.length > 0 ? { ttft_ms: 380, tps: 62.5 } : {}),
      accounts,
    };
  });
  return {
    ...base,
    published: true,
    revision_id: rev.id,
    revision_no: rev.revision_no,
    strategy: rev.strategy,
    ...(reach ? { gateway_instance_id: state.gatewayInstanceId } : {}),
    members,
  };
}

function handleResetCooldown(state: GatewayMockState, c: ApiCtx) {
  const badArg = (field: string, msg = `invalid ${field}`) =>
    c.err(400, "INVALID_ARGUMENT", { field }, msg);
  const badBody = (msg: string) => c.err(400, "INVALID_ARGUMENT", undefined, msg);
  const raw = c.req.postData() ?? "";
  const text = raw.trim();
  if (raw && !text) return badBody("request body must be a JSON object");
  let b: Record<string, unknown> = {};
  if (text) {
    let parsed: unknown;
    try {
      parsed = JSON.parse(text);
    } catch {
      return badBody("invalid request body");
    }
    if (!parsed || typeof parsed !== "object" || Array.isArray(parsed))
      return badBody("request body must be a JSON object");
    const dup = findDuplicateTopLevelJSONKey(text);
    if (dup !== null) return badArg(dup, `duplicate field: ${dup}`);
    b = parsed as Record<string, unknown>;
    for (const [k, v] of Object.entries(b)) {
      if (!RESET_FIELDS.has(k)) return badArg(k, `unknown field: ${k}`);
      if (v === null) return badArg(k, `${k} must not be null`);
    }
  }
  const f: Record<string, string> = {};
  for (const [field, maxLen] of Object.entries(RESET_MAX)) {
    const v = b[field];
    if (v === undefined) continue;
    if (typeof v !== "string" || [...v].length > maxLen || !v.trim()) return badArg(field);
    f[field] = v.trim();
  }
  if (f.protocol && !["chat", "responses", "anthropic"].includes(f.protocol))
    return badArg("protocol");
  for (const bf of ["drain_only", "reset_drain"])
    if (b[bf] !== undefined && typeof b[bf] !== "boolean") return badArg(bf);
  const [drainOnly, resetDrain] = [b.drain_only === true, b.reset_drain === true];
  const hasFilter = Boolean(
    f.member_id || f.account_id || f.provider_id || f.backend_model || f.protocol,
  );
  if (drainOnly && hasFilter) return badArg("drain_only");
  if (!drainOnly && f.account_id && !f.provider_id && !f.member_id) return badArg("provider_id");

  const g = state.groups.find((x) => x.id === c.params[0]);
  if (!g) return c.notFound();
  const rev = state.revisions[g.id]?.find((r) => r.id === g.published_revision_id);
  if (!rev) return c.err(409, "INVALID_STATE", undefined, "unpublished");
  if (f.expected_revision_id && f.expected_revision_id !== rev.id)
    return c.err(
      409,
      "CONFLICT",
      { expected_revision_id: f.expected_revision_id, current_revision_id: rev.id },
      "published revision changed",
    );
  let matched = 0;
  const matchedIds = new Set<string>();
  if (!drainOnly) {
    for (const mem of rev.members) {
      if (
        (f.member_id && mem.id !== f.member_id) ||
        (f.provider_id && mem.provider_id !== f.provider_id) ||
        (f.backend_model && mem.backend_model !== f.backend_model)
      )
        continue;
      const prov = state.providers.find((p) => p.id === mem.provider_id);
      if (!prov) continue;
      const backendExt =
        prov.provider_kind === "external_connector" && prov.conversion === "backend";
      if (f.protocol && !backendExt && mem.protocol !== f.protocol) continue;
      if (prov.provider_kind === "external_connector") {
        if (!f.account_id) matched += 1;
        continue;
      }
      for (const a of state.accounts[mem.provider_id] ?? []) {
        if (f.account_id && a.id !== f.account_id) continue;
        matched += 1;
        matchedIds.add(a.id);
      }
    }
    if (hasFilter && matched === 0) return c.notFound();
  }
  if (!state.gatewayReachable) return c.err(503, "UNAVAILABLE", undefined, "offline");
  if (f.expected_gateway_instance_id && f.expected_gateway_instance_id !== state.gatewayInstanceId)
    return c.err(409, "CONFLICT", undefined, "gateway replica changed");

  let [cleared, clearedSunk] = [0, 0];
  for (const id of matchedIds) {
    const cd = state.routeCooldowns[id];
    if (!cd) continue;
    cleared += 1;
    if (cd.sunk) clearedSunk += 1;
    delete state.routeCooldowns[id];
  }
  const drainReset = Boolean((resetDrain || drainOnly) && state.routeDrainCursors[rev.id]);
  if (drainReset) delete state.routeDrainCursors[rev.id];
  return c.ok({
    route_group_id: g.id,
    revision_id: rev.id,
    cleared_cooldowns: cleared,
    cleared_sunk: clearedSunk,
    cleared_slow_starts: 0,
    drain_reset: drainReset,
    reset_at: inMs(0),
  });
}

export async function mockModelGateway(
  page: Page,
  _opts: { persona: Persona },
): Promise<GatewayMockState> {
  const state: GatewayMockState = {
    ...emptyArrays("providers groups writes responses llmRequests externalReads operations"),
    ...emptyObjects("accounts models revisions routeCooldowns routeDrainCursors"),
    presets: structuredClone(DEFAULT_PRESETS),
    gatewayReachable: true,
    gatewayInstanceId: "mgwinst_e2e_primary",
    plugins: Object.fromEntries(
      PLUGIN_KEYS.map((k) => [
        k,
        {
          status: k === "opengent" ? "enabled" : "disabled",
          status_source: "default",
          platform_status: "allowed",
        },
      ]),
    ) as Record<PluginKey, PluginState>,
  };
  const id = makeIdGen();
  const tenantDefault = (key: PluginKey) =>
    state.plugins[key].tenant_default_status ?? (key === "opengent" ? "enabled" : "disabled");
  const pluginCommon = (key: PluginKey) => {
    const st = state.plugins[key];
    return {
      id: PLUGIN_META[key].id,
      plugin_key: key,
      ...pluginCatalog(key),
      integrity: st.integrity ?? ("verified" as const),
      allow_dedicated_management: st.allow_dedicated_management ?? false,
    };
  };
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
    const base = pluginCommon(key);
    return {
      ...base,
      ...st,
      available: reason === undefined,
      ...(reason ? { unavailable_reason: reason } : {}),
      capabilities: [...base.manifest.capabilities, ...base.manifest.optional_capabilities].map(
        (capability) =>
          !VERIFIED.includes(capability)
            ? { capability, status: "unsupported" as const, reason: "not_verified" as const }
            : reason
              ? { capability, status: "unsupported" as const, reason }
              : { capability, status: "supported" as const },
      ),
      connection_count: state.providers.filter((p) => p.plugin_key === key).length,
      default_status: tenantDefault(key),
    };
  };
  const platformPlugin = (key: PluginKey): PlatformPlugin => ({
    ...pluginCommon(key),
    platform_status: state.plugins[key].platform_status,
    tenants_with_connections: state.providers.some((p) => p.plugin_key === key) ? 1 : 0,
    updated_at: NOW,
    tenant_default_status: tenantDefault(key),
    tenants_using_default: 2,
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
  const capOf = (p: Provider, name: string) =>
    capsOf(p).items.find((x) => x.capability === name) as
      | { status: string; reason?: string }
      | undefined;
  const onPlugin = itemOf(
    () => PLUGIN_KEYS,
    (k, c) => PLUGIN_META[k].id === c.params[0],
  );
  const onProv = itemOf(() => state.providers);
  const onGroup = itemOf(() => state.groups);

  const preRoutes: RouteTable = {
    "GET /usage/llm(/report)?": (c) => {
      state.llmRequests.push({ path: c.path, params: Object.fromEntries(c.url.searchParams) });
      const [from, to] = [c.q("from") ?? "2026-10-20", c.q("to") ?? "2026-10-21"];
      const common = {
        from,
        to,
        tz: c.q("tz") ?? "Asia/Shanghai",
        cost_visible: true,
        totals: metrics(150, 5, 350_000, 70_000),
        total_cost: cost("2.1", ALICE.unpriced + BOB.unpriced),
      };
      const row = (key: string, label: string, u: typeof ALICE) => ({
        key,
        label,
        metrics: u.metrics,
        cost: cost(u.usd, u.unpriced),
      });
      return c.ok(
        c.path === "/usage/llm"
          ? {
              ...common,
              daily: [
                { date: from, metrics: ALICE.metrics },
                { date: to, metrics: BOB.metrics },
              ],
            }
          : {
              ...common,
              group_by: c.q("group_by") ?? "member",
              items: [row("usr_1", "Alice Zhang", ALICE), row("usr_2", "Bob Li", BOB)],
            },
      );
    },
    "GET /usage/llm/requests": (c) => {
      state.llmRequests.push({ path: c.path, params: Object.fromEntries(c.url.searchParams) });
      const status = c.q("status");
      const second = c.q("page_token") === "req_p2";
      const rows = status ? REQUESTS.filter((r) => r.status === status) : REQUESTS;
      return c.ok({
        from: c.q("from") ?? "2026-10-22",
        to: c.q("to") ?? "2026-10-23",
        tz: c.q("tz") ?? "Asia/Shanghai",
        items: status ? rows : second ? rows.slice(1) : rows.slice(0, 1),
        ...(!status && !second ? { next_page_token: "req_p2" } : {}),
      });
    },
    "GET /platform/model-gateway/plugins": (c) => c.list(PLUGIN_KEYS.map(platformPlugin)),
    "POST /platform/model-gateway/plugins/{id}:(allow|deny)": onPlugin((k, c) => {
      c.body();
      state.plugins[k].platform_status = c.params[1] === "allow" ? "allowed" : "denied";
      return c.ok(platformPlugin(k));
    }),
    "POST /platform/model-gateway/plugins/{id}:set-dedicated-management": onPlugin((k, c) => {
      state.plugins[k].allow_dedicated_management = Boolean(c.body().allow_dedicated_management);
      return c.ok(platformPlugin(k));
    }),
    "POST /platform/model-gateway/plugins/{id}:set-tenant-default": onPlugin((k, c) => {
      const next = c.body().tenant_default_status as "enabled" | "disabled";
      const st = state.plugins[k];
      st.tenant_default_status = next;
      if (st.status_source === "default") st.status = next;
      return c.ok(platformPlugin(k));
    }),
  };

  const gwRoutes: RouteTable = {
    ...listProps(
      state,
      "/model-gateway/presets:presets /model-gateway/providers:providers /model-route-groups:groups",
    ),
    "GET /model-gateway/plugins": (c) => c.list(PLUGIN_KEYS.map(tenantPlugin)),
    "POST /model-gateway/plugins/{id}:(enable|disable)": onPlugin((k, c) => {
      c.body();
      const st = state.plugins[k];
      if (c.params[1] === "enable" && st.platform_status === "denied")
        return c.err(409, "MODEL_GATEWAY_PLUGIN_NOT_ALLOWED", undefined, "x");
      Object.assign(st, {
        status: c.params[1] === "enable" ? "enabled" : "disabled",
        status_source: "tenant",
      });
      return c.ok(tenantPlugin(k));
    }),
    "POST /model-gateway/providers": (c) => {
      const b = c.body();
      const pluginKey = b.plugin_key as PluginKey;
      const plugin = tenantPlugin(pluginKey);
      if (!plugin.available) {
        return c.err(
          409,
          plugin.unavailable_reason === "platform_denied"
            ? "MODEL_GATEWAY_PLUGIN_NOT_ALLOWED"
            : "MODEL_GATEWAY_PLUGIN_DISABLED",
          undefined,
          "x",
        );
      }
      const native = pluginKey === "opengent";
      if (b.management_scope === "dedicated") {
        if (!state.plugins[pluginKey].allow_dedicated_management)
          return c.err(
            409,
            "MODEL_GATEWAY_DEDICATED_NOT_ALLOWED",
            { reason: "platform_disallowed" },
            "x",
          );
        if (b.dedicated_attestation !== b.name)
          return c.err(400, "INVALID_ARGUMENT", { field: "dedicated_attestation" }, "x");
      }
      const p = nativeProvider({
        id: id("mgw"),
        plugin_key: pluginKey,
        provider_kind: native ? "native" : "external_connector",
        name: String(b.name),
        upstream_provider: native
          ? (b.upstream_provider as Provider["upstream_provider"]) || "openai_compatible"
          : "",
        base_api: (b.base_api as Provider["base_api"]) ?? (native ? "chat" : undefined),
        auth_header: (b.auth_header as Provider["auth_header"]) ?? "",
        fetch_models: b.fetch_models !== false,
        ...strFields(
          b,
          "upstream_base_url chat_base_url responses_base_url anthropic_base_url models_url inference_base_url management_base_url external_scope_ref backend_version",
        ),
        inference_key_last4: last4(b.inference_api_key),
        management_key_last4: last4(b.management_api_key),
        status: (b.status as Provider["status"]) ?? "active",
        allowed_project_ids: (b.allowed_project_ids as string[]) ?? [],
        model_sync: b.model_sync === "on" ? "on" : "off",
        auto_disable_missing: b.auto_disable_missing === true,
        disable_on_empty_list: b.auto_disable_missing === true && b.disable_on_empty_list === true,
        notify_email: b.auto_disable_missing === true && b.notify_email === true,
      });
      if (b.management_scope === "dedicated")
        Object.assign(p, { dedicated_attested_at: TS, dedicated_attested_by: "usr_admin" });
      if (b.management_scope === "self" || b.management_scope === "dedicated")
        probeManagement(p, b.management_scope);
      state.providers.push(p);
      if (Array.isArray(b.accounts)) {
        state.accounts[p.id] = (
          b.accounts as { account_label?: string; api_key?: string; status?: Account["status"] }[]
        ).map((item, idx) => ({
          id: id("mga"),
          provider_id: p.id,
          account_label: item.account_label || `Key ${idx + 1}`,
          auth_kind: "api_key",
          status: item.status ?? "active",
          credential_last4: last4(item.api_key),
          external_account_ref: "",
          limits: {},
          ...STAMPS,
        }));
      }
      return c.created(p);
    },
    "PATCH /model-gateway/providers/{id}": onProv((p, c) => {
      const b = c.body();
      Object.assign(
        p,
        strFields(
          b,
          "name upstream_base_url chat_base_url responses_base_url anthropic_base_url gemini_base_url models_url inference_base_url management_base_url",
        ),
      );
      if (typeof b.status === "string") p.status = b.status as Provider["status"];
      if (Array.isArray(b.account_keys)) {
        const accts = state.accounts[p.id] ?? [];
        const replaced = new Set<string>();
        for (const item of b.account_keys as { account_id?: string; api_key?: string }[]) {
          const acc = accts.find((x) => x.id === item.account_id);
          if (acc && typeof item.api_key === "string") {
            acc.credential_last4 = last4(item.api_key);
            replaced.add(acc.id);
          }
        }
        if (b.discard_credentials === true) {
          for (const acc of accts) {
            if (!replaced.has(acc.id)) {
              acc.credential_last4 = "";
              acc.status = "disabled";
            }
          }
        }
      }
      return c.ok(p);
    }),
    "POST /model-gateway/providers/{id}:rotate-inference-key": onProv((p, c) => {
      c.body();
      const cap = capOf(p, "tokens.issue");
      if (cap?.status !== "supported")
        return c.err(
          409,
          "MODEL_GATEWAY_CAPABILITY_UNAVAILABLE",
          { reason: cap?.reason ?? "not_offered" },
          "x",
        );
      if (
        state.operations.some(
          (o) => o.provider_id === p.id && o.status !== "succeeded" && o.status !== "failed",
        )
      )
        return c.err(409, "OPERATION_IN_PROGRESS", undefined, "x");
      const o: Operation = {
        id: id("mgo"),
        provider_id: p.id,
        type: "rotate_inference_key",
        status: "pending",
        error_code: "",
        warnings: [],
        created_at: TS,
      };
      state.operations.unshift(o);
      return c.accepted(o);
    }),
    "GET /model-gateway/operations/{id}": itemOf(() => state.operations)((o, c) => {
      if (o.status === "pending")
        Object.assign(o, { status: "running", started_at: "2026-10-25T08:00:01Z" });
      else if (o.status === "running") {
        Object.assign(o, { status: "succeeded", finished_at: "2026-10-25T08:00:05Z" });
        const p = state.providers.find((x) => x.id === o.provider_id);
        if (p) p.inference_key_last4 = `rot${state.operations.length}`;
      }
      return c.ok(o);
    }),
    "GET /model-gateway/providers/{id}/operations": (c) =>
      c.list(state.operations.filter((o) => o.provider_id === c.params[0])),
    "POST /model-gateway/providers/{id}:check-management": onProv((p, c) => {
      if (p.management_scope === "none") return c.err(409, "INVALID_STATE", undefined, "x");
      probeManagement(p, p.management_scope);
      return c.ok(p);
    }),
    "GET /model-gateway/providers/{id}": onProv(okItem),
    "GET /model-gateway/providers/{id}/model-sync": onProv((p, c) =>
      c.ok({
        ...pick(p, "model_sync auto_disable_missing disable_on_empty_list notify_email"),
        truncated: false,
        addable: [],
      }),
    ),
    "GET /model-gateway/providers/{id}/capabilities": onProv((p, c) => c.ok(capsOf(p))),
    "GET /model-gateway/providers/{id}/reconciliation": onProv((p, c) => {
      const to = c.q("to") ?? new Date().toISOString().slice(0, 10);
      const from = c.q("from") ?? to;
      const field = reconcileRangeError(from, to);
      if (field) return c.err(400, "INVALID_ARGUMENT", { field }, "x");
      state.externalReads.push(`${p.id} reconciliation ${from} ${to}`);
      return c.ok(
        capOf(p, "usage.reconcile")?.status !== "supported" || p.plugin_key !== "new-api"
          ? { ok: false, error_class: "unsupported", checked_at: TS, from, to }
          : napiReconciliation(from, to),
      );
    }),
    "GET /model-gateway/providers/{id}/external-(quota|usage|pricing|routes|accounts)": onProv(
      (p, c) => {
        const kind = c.params[1]!;
        const requestId = c.q("request_id");
        state.externalReads.push(`${p.id} ${kind}${requestId ? ` ${requestId}` : ""}`);
        if (capOf(p, `${kind}.read`)?.status !== "supported")
          return c.ok({ ok: false, error_class: "unsupported", checked_at: TS });
        if (p.plugin_key === "new-api") return c.ok(napiExternal(kind, p, requestId));
        return c.ok(
          p.plugin_key === "cliproxyapi"
            ? CPA_EXTERNAL[kind as keyof typeof CPA_EXTERNAL]
            : EXTERNAL[kind as keyof typeof EXTERNAL],
        );
      },
    ),
    "GET /model-gateway/providers/{id}/accounts": (c) => c.list(state.accounts[c.params[0]!] ?? []),
    "POST /model-gateway/providers/{id}/accounts": (c) => {
      const pid = c.params[0]!;
      const b = c.body();
      const a: Account = {
        id: id("mga"),
        provider_id: pid,
        account_label: String(b.account_label),
        auth_kind: "api_key",
        status: (b.status as Account["status"]) ?? "active",
        credential_last4: last4(b.api_key),
        external_account_ref: "",
        limits: (b.limits as Account["limits"]) ?? {},
        ...STAMPS,
      };
      (state.accounts[pid] ??= []).push(a);
      return c.created(a);
    },
    "PATCH /model-gateway/providers/{pid}/accounts/{aid}": itemOf(
      (c) => state.accounts[c.params[0]!] ?? [],
      (a, c) => a.id === c.params[1],
    )((a, c) => {
      const b = c.body();
      if (typeof b.api_key === "string") a.credential_last4 = last4(b.api_key);
      if (typeof b.account_label === "string") a.account_label = b.account_label;
      return c.ok(a);
    }),
    "GET /model-gateway/providers/{id}/models": (c) => c.list(state.models[c.params[0]!] ?? []),
    "POST /model-gateway/providers/{id}/models": (c) => {
      const pid = c.params[0]!;
      const b = c.body();
      const e = catalogEntry({
        id: id("mce"),
        provider_id: pid,
        ...strFields(b, "backend_model backend_route_ref model_slug display_name"),
        protocols: b.protocols as Entry["protocols"],
        enabled: b.enabled !== false,
        ...(b.price ? { price: b.price as Entry["price"] } : {}),
      });
      (state.models[pid] ??= []).push(e);
      return c.created(e);
    },
    "POST /model-route-groups": createIn(state.groups, (b) => ({
      id: id("mrg"),
      ...strFields(b, "name model_slug description"),
      strategy: "order" as const,
      status: "draft" as const,
      draft_version: 1,
      members: [],
      allowed_project_ids: [],
      ...STAMPS,
    })),
    "POST /model-route-groups/{id}:publish": onGroup((g, c) => {
      if (c.body().expected_version !== g.draft_version)
        return c.err(409, "CONFLICT", undefined, "x");
      const revs = (state.revisions[g.id] ??= []);
      const r: Revision = {
        id: id("mrr"),
        route_group_id: g.id,
        revision_no: revs.length + 1,
        strategy: g.strategy,
        members: g.members.map((x) => ({
          ...x,
          plugin_key: state.providers.find((p) => p.id === x.provider_id)?.plugin_key,
        })),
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
      return c.ok({ route_group: g, revision: r });
    }),
    "GET /model-route-groups/{id}/health": onGroup((g, c) => c.ok(buildGroupHealth(state, g))),
    "POST /model-route-groups/{id}:reset-cooldown": (c) => handleResetCooldown(state, c),
    "GET /model-route-groups/{id}/revisions": (c) => c.list(state.revisions[c.params[0]!] ?? []),
    "GET /model-route-groups/{id}/revisions/{rid}": itemOf(
      (c) => state.revisions[c.params[0]!] ?? [],
      (r, c) => r.id === c.params[1],
    )(okItem),
    "GET /model-route-groups/{id}": onGroup(okItem),
    "PATCH /model-route-groups/{id}": onGroup((g, c) => {
      const b = c.body();
      if (b.expected_version !== g.draft_version) return c.err(409, "CONFLICT", undefined, "x");
      if (Array.isArray(b.members)) {
        g.members = (b.members as S["ModelRouteMember"][]).map((x, i) => ({
          ...x,
          backend_route_ref: x.backend_route_ref ?? "",
          priority: i,
          weight: x.weight ?? 1,
        }));
      }
      if (b.strategy) g.strategy = b.strategy as Group["strategy"];
      g.draft_version += 1;
      return c.ok(g);
    }),
  };

  await mountRoutes(
    page,
    [
      preRoutes,
      (c) =>
        !c.path.startsWith("/model-gateway/") && !c.path.startsWith("/model-route-groups")
          ? c.route.fallback()
          : false,
      gwRoutes,
    ],
    { writes: state.writes, responses: state.responses },
  );
  return state;
}

function findDuplicateTopLevelJSONKey(raw: string): string | null {
  const seen = new Set<string>();
  let depth = 0;
  let expectKey = false;
  for (const [tok] of raw.matchAll(/"(?:\\.|[^"\\])*"|[{}[\]:,]/g)) {
    if (tok === "{" || tok === "[") {
      if (++depth === 1 && tok === "{") expectKey = true;
    } else if (tok === "}" || tok === "]") {
      depth -= 1;
    } else if (depth === 1 && tok === ",") {
      expectKey = true;
    } else if (depth === 1 && tok === ":") {
      expectKey = false;
    } else if (depth === 1 && expectKey && tok[0] === '"') {
      const key = JSON.parse(tok) as string;
      if (seen.has(key)) return key;
      seen.add(key);
      expectKey = false;
    }
  }
  return null;
}
