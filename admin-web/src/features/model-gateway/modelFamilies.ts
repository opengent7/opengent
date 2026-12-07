import type { Protocol, RouteStrategy } from "~/features/model-gateway/api";

/**
 * Respells a single typed Base URL when switching protocol tabs in the Magpie-style provider
 * editor: OpenAI Chat / Responses prefer `/v1`, Anthropic prefers the root without `/v1`.
 */
export function respellBaseUrl(raw: string, fromApi: Protocol, toApi: Protocol): string {
  const trimmed = raw.trim().replace(/\/+$/, "");
  if (!trimmed || fromApi === toApi) return raw;
  try {
    const u = new URL(trimmed);
    const p = u.pathname.replace(/\/+$/, "");
    if (toApi === "anthropic") {
      if (p === "/v1") {
        u.pathname = "";
        return u.toString().replace(/\/+$/, "");
      }
      if (p.endsWith("/v1")) {
        u.pathname = p.slice(0, -3);
        return u.toString().replace(/\/+$/, "");
      }
      return trimmed;
    }
    if (fromApi === "anthropic" && p === "") {
      u.pathname = "/v1";
      return u.toString().replace(/\/+$/, "");
    }
    return trimmed;
  } catch {
    return raw;
  }
}

/**
 * Converts a legacy `upstream_base_url` (which routed via `joinUnder` by appending `v1/...`
 * unless the path already ended with `/v1`) into an equivalent per-protocol versioned base URL
 * (`joinEndpoint`) so duplicating a legacy provider preserves exact wire paths (e.g. `/api` ->
 * `/api/v1` for Chat/Responses so requests still target `/api/v1/responses`, while Anthropic stays
 * `/api` so requests still target `/api/v1/messages`).
 */
export function legacyBaseToVersionedUrl(raw: string, proto: Protocol): string {
  const trimmed = raw.trim().replace(/\/+$/, "");
  if (!trimmed) return "";
  try {
    const u = new URL(trimmed);
    const p = u.pathname.replace(/\/+$/, "");
    if (proto === "anthropic") {
      if (p === "/v1") {
        u.pathname = "";
      } else if (p.endsWith("/v1")) {
        u.pathname = p.slice(0, -3);
      } else {
        u.pathname = p;
      }
      return u.toString().replace(/\/+$/, "");
    }
    u.pathname = p.endsWith("/v1") ? p : `${p}/v1`;
    return u.toString().replace(/\/+$/, "");
  } catch {
    return trimmed;
  }
}

/** Extract clean host label for the editor header link (e.g. `tokenrhythm.studio`). */
export function displayHost(raw: string | undefined): string {
  if (!raw?.trim()) return "";
  try {
    return new URL(raw.trim()).host;
  } catch {
    return "";
  }
}

/** Format context window size like Magpie chips: `1M`, `200K`, `128K`. */
export function formatContextTokens(tokens: number | undefined | null): string {
  if (!tokens || tokens <= 0) return "";
  if (tokens >= 1_000_000) {
    const m = tokens / 1_000_000;
    return Number.isInteger(m) ? `${m}M` : `${m.toFixed(1)}M`;
  }
  if (tokens >= 1_000) {
    return `${Math.round(tokens / 1_000)}K`;
  }
  return String(tokens);
}

export type ModelFamily =
  | "DeepSeek"
  | "智谱"
  | "Claude"
  | "OpenAI"
  | "Qwen"
  | "Gemini"
  | "MiniMax"
  | "Kimi"
  | "Llama"
  | "Mistral"
  | "other";

const FAMILY_RULES: readonly [RegExp, ModelFamily][] = [
  [/deepseek/i, "DeepSeek"],
  [/(?:^|[/\-_])glm[-_.\d]|zhipu|chatglm/i, "智谱"],
  [/claude/i, "Claude"],
  [/(?:^|[/\-_])(?:gpt|o[134](?:[-_]|$)|chatgpt|codex)/i, "OpenAI"],
  [/qwen|qwq|qvq/i, "Qwen"],
  [/gemini|gemma/i, "Gemini"],
  [/minimax|abab/i, "MiniMax"],
  [/kimi|moonshot/i, "Kimi"],
  [/llama/i, "Llama"],
  [/mistral|mixtral|codestral|pixtral/i, "Mistral"],
];

/** Classify a model ID into a Magpie-style display family group. */
export function classifyModelFamily(modelId: string): ModelFamily {
  for (const [re, family] of FAMILY_RULES) {
    if (re.test(modelId)) return family;
  }
  return "other";
}

export type FamilyGroup<T> = {
  family: ModelFamily;
  items: T[];
};

const FAMILY_ORDER: readonly ModelFamily[] = [
  "Claude",
  "OpenAI",
  "DeepSeek",
  "智谱",
  "Qwen",
  "Gemini",
  "MiniMax",
  "Kimi",
  "Llama",
  "Mistral",
  "other",
];

/** Group items into Magpie-style model family buckets, preserving stable order. */
export function groupByModelFamily<T>(
  items: readonly T[],
  getId: (item: T) => string,
): FamilyGroup<T>[] {
  const buckets = new Map<ModelFamily, T[]>();
  for (const item of items) {
    const fam = classifyModelFamily(getId(item));
    const list = buckets.get(fam);
    if (list) list.push(item);
    else buckets.set(fam, [item]);
  }
  const out: FamilyGroup<T>[] = [];
  for (const fam of FAMILY_ORDER) {
    const list = buckets.get(fam);
    if (list && list.length > 0) out.push({ family: fam, items: list });
  }
  return out;
}

/**
 * Heuristic for Magpie's "每系最新" (Latest per family) filter: keeps up to the top 3
 * highest-versioned / newest-looking models in each family bucket.
 */
export function latestPerFamily<T>(items: readonly T[], getId: (item: T) => string): T[] {
  const score = (id: string) => {
    const nums = [...id.matchAll(/\d+(?:\.\d+)?/g)].map((m) => Number.parseFloat(m[0]));
    const major = nums[0] ?? 0;
    const minor = nums[1] ?? 0;
    const dateMatch = id.match(/(20\d{6}|\d{4}-\d{2}-\d{2})/);
    const dateBoost = dateMatch ? Number.parseInt(dateMatch[0].replace(/-/g, ""), 10) : 0;
    return major * 1e10 + minor * 1e6 + dateBoost;
  };
  const out: T[] = [];
  for (const g of groupByModelFamily(items, getId)) {
    const ranked = [...g.items].sort((a, b) => score(getId(b)) - score(getId(a)));
    out.push(...ranked.slice(0, 3));
  }
  return out;
}

/** Split single or pasted multi-key text (newlines or commas) into trimmed unique non-empty keys. */
export function parseBulkApiKeys(raw: string): string[] {
  const parts = raw
    .split(/[\r\n,;]+/)
    .map((s) => s.trim())
    .filter(Boolean);
  return [...new Set(parts)];
}

/** Matches backend `domain.SinkableStrategy` / Magpie `sinkable`. */
export function isSinkableStrategy(strategy: RouteStrategy): boolean {
  return strategy !== "rotate" && strategy !== "weighted" && strategy !== "manual";
}
