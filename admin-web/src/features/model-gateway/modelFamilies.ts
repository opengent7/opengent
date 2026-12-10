import type { Protocol, RouteStrategy } from "~/features/model-gateway/api";

/** OpenAI Chat/Responses prefer /v1; Anthropic and Gemini prefer the root without /v1 or /v1beta. */
export function respellBaseUrl(raw: string, fromApi: Protocol, toApi: Protocol): string {
  const trimmed = raw.trim().replace(/\/+$/, "");
  if (!trimmed || fromApi === toApi) return raw;
  try {
    const u = new URL(trimmed);
    const p = u.pathname.replace(/\/+$/, "");
    if (toApi === "anthropic" || toApi === "gemini") {
      if (p === "/v1" || p === "/v1beta") {
        u.pathname = "";
        return u.toString().replace(/\/+$/, "");
      }
      if (p.endsWith("/v1")) {
        u.pathname = p.slice(0, -3);
        return u.toString().replace(/\/+$/, "");
      }
      if (p.endsWith("/v1beta")) {
        u.pathname = p.slice(0, -7);
        return u.toString().replace(/\/+$/, "");
      }
      return trimmed;
    }
    if ((fromApi === "anthropic" || fromApi === "gemini") && p === "") {
      u.pathname = "/v1";
      return u.toString().replace(/\/+$/, "");
    }
    return trimmed;
  } catch {
    return raw;
  }
}

/** Maps legacy upstream_base_url (joinUnder) to per-protocol versioned URLs: /api -> /api/v1 for OpenAI, /api for Anthropic/Gemini. */
export function legacyBaseToVersionedUrl(raw: string, proto: Protocol): string {
  const trimmed = raw.trim().replace(/\/+$/, "");
  if (!trimmed) return "";
  try {
    const u = new URL(trimmed);
    const p = u.pathname.replace(/\/+$/, "");
    if (proto === "anthropic" || proto === "gemini") {
      if (p === "/v1" || p === "/v1beta") {
        u.pathname = "";
      } else if (p.endsWith("/v1")) {
        u.pathname = p.slice(0, -3);
      } else if (p.endsWith("/v1beta")) {
        u.pathname = p.slice(0, -7);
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

export function displayHost(raw: string | undefined): string {
  if (!raw?.trim()) return "";
  try {
    return new URL(raw.trim()).host;
  } catch {
    return "";
  }
}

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
  | "Grok"
  | "MiniMax"
  | "Kimi"
  | "豆包"
  | "混元"
  | "Llama"
  | "Mistral"
  | "other";

const FAMILY_RULES: readonly [RegExp, ModelFamily][] = [
  [/deepseek/i, "DeepSeek"],
  [/(?:^|[/\-_])glm(?:[-_.\d]|$)|zhipu|chatglm/i, "智谱"],
  [/claude/i, "Claude"],
  [/(?:^|[/\-_])(?:gpt|o[134](?:[-_.]|$)|chatgpt|codex)/i, "OpenAI"],
  [/qwen|qwq|qvq/i, "Qwen"],
  [/gemini|gemma/i, "Gemini"],
  [/(?:^|[/\-_])grok(?:[-_.\d]|$)/i, "Grok"],
  [/minimax|abab/i, "MiniMax"],
  [/kimi|moonshot/i, "Kimi"],
  [/doubao|(?:^|[/\-_])seed[-_.\d]/i, "豆包"],
  [/hunyuan/i, "混元"],
  [/llama/i, "Llama"],
  [/mistral|mixtral|codestral|pixtral|devstral|magistral/i, "Mistral"],
];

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
  "Gemini",
  "DeepSeek",
  "智谱",
  "Qwen",
  "Grok",
  "MiniMax",
  "Kimi",
  "豆包",
  "混元",
  "Llama",
  "Mistral",
  "other",
];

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

const NON_CHAT_MODEL_RE =
  /(?:^|[/\-_.])(?:embed(?:ding)?s?|rerank(?:er)?|moderation|whisper|transcribe|tts|speech|audio|realtime|dall-?e|imagen|image|video|sora|veo|flux|midjourney|ocr|asr|diarize)(?:$|[/\-_.\d])/i;

const LEGACY_SUBFAMILY_RE = /(?:^|[/\-_])(?:gemma|abab|moonshot|chatglm)(?:$|[-_.\d])/i;
const UNSTABLE_TAG_RE =
  /(?:^|[-_.])(?:preview|exp|experimental|beta|alpha|free|deprecated)(?:$|[-_.])/i;
const HIGH_TIER_RE = /(?:^|[-_.])(?:opus|ultra|max|pro|flagship|large|codex|reasoner)(?:$|[-_.])/i;
const SMALL_TIER_RE =
  /(?:^|[-_.])(?:haiku|flash|mini|nano|lite|air|small|fast|turbo|instant)(?:$|[-_.])/i;

type ParsedModelRank = {
  canonicalBase: string;
  legacySubfamily: boolean;
  major: number;
  minor: number;
  patch: number;
  unstable: boolean;
  tier: number;
  dateScore: number;
  mmddScore: number;
  revScore: number;
  hasDateOrRev: boolean;
};

function parseModelRank(rawId: string): ParsedModelRank {
  const trimmed = rawId.trim().toLowerCase();
  const slashIdx = trimmed.lastIndexOf("/");
  const baseName = slashIdx >= 0 ? trimmed.slice(slashIdx + 1) : trimmed;

  let dateScore = 0;
  let mmddScore = 0;
  let revScore = 0;
  let hasDateOrRev = false;

  // Strip dates and numeric revisions first so they never masquerade as version numbers.
  let canonical = baseName
    .replace(
      /(?:^|[-_])(20\d{2})-(0[1-9]|1[0-2])-(0[1-9]|[12]\d|3[01])(?=$|[-_])/g,
      (_, y, m, d) => {
        dateScore = Math.max(dateScore, Number.parseInt(`${y}${m}${d}`, 10));
        hasDateOrRev = true;
        return "";
      },
    )
    .replace(/(?:^|[-_])(20\d{2})(0[1-9]|1[0-2])(0[1-9]|[12]\d|3[01])(?=$|[-_])/g, (_, y, m, d) => {
      dateScore = Math.max(dateScore, Number.parseInt(`${y}${m}${d}`, 10));
      hasDateOrRev = true;
      return "";
    })
    .replace(/(?:^|[-_])(2[3-9])(0[1-9]|1[0-2])(0[1-9]|[12]\d|3[01])(?=$|[-_])/g, (_, y, m, d) => {
      dateScore = Math.max(dateScore, Number.parseInt(`20${y}${m}${d}`, 10));
      hasDateOrRev = true;
      return "";
    })
    .replace(/(?:^|[-_])(0[1-9]|1[0-2])-(20\d{2})(?=$|[-_])/g, (_, m, y) => {
      dateScore = Math.max(dateScore, Number.parseInt(`${y}${m}00`, 10));
      hasDateOrRev = true;
      return "";
    })
    .replace(/(?:^|[-_])(2[3-9])(0[1-9]|1[0-2])(?=$|[-_])/g, (_, y, m) => {
      dateScore = Math.max(dateScore, Number.parseInt(`20${y}${m}00`, 10));
      hasDateOrRev = true;
      return "";
    })
    .replace(/(?:^|[-_])(0[1-9]|1[0-2])-(0[1-9]|[12]\d|3[01])(?=$|[-_])/g, (_, m, d) => {
      mmddScore = Math.max(mmddScore, Number.parseInt(`${m}${d}`, 10));
      hasDateOrRev = true;
      return "";
    })
    .replace(/(?:^|[-_])(0[1-9]|1[0-2])(0[1-9]|[12]\d|3[01])(?=$|[-_])/g, (_, m, d) => {
      mmddScore = Math.max(mmddScore, Number.parseInt(`${m}${d}`, 10));
      hasDateOrRev = true;
      return "";
    })
    .replace(/(?:^|[-_])(0\d{2})(?=$|[-_])/g, (_, rev) => {
      revScore = Math.max(revScore, Number.parseInt(rev, 10));
      hasDateOrRev = true;
      return "";
    });

  canonical = canonical.replace(/[-_]+$/g, "");

  // Strip parameter counts (72b, a22b), MoE expert counts (128e), context lengths (128k, 1m), and quantization tags.
  const versionText = canonical
    .replace(/(?:^|[-_])a?\d+(?:\.\d+)?[bkm](?=$|[-_])/g, "")
    .replace(/(?:^|[-_])\d+e(?=$|[-_])/g, "")
    .replace(
      /(?:^|[-_])(?:fp4|fp8|fp16|bf16|int4|int8|q[2-8](?:_[a-z0-9]+)?|awq|gptq)(?=$|[-_])/g,
      "",
    );

  const versionParts: number[] = [];
  for (const m of versionText.matchAll(/\d+(?:\.\d+)*/g)) {
    const segs = m[0].split(".").map((s) => Number.parseInt(s, 10));
    if (segs[0] !== undefined && segs[0] >= 100) continue;
    for (const n of segs) {
      if (Number.isFinite(n) && n < 100) {
        versionParts.push(n);
      }
      if (versionParts.length >= 3) break;
    }
    if (versionParts.length >= 3) break;
  }

  const tier = HIGH_TIER_RE.test(canonical) ? 2 : SMALL_TIER_RE.test(canonical) ? 0 : 1;

  return {
    canonicalBase: canonical || baseName,
    legacySubfamily: LEGACY_SUBFAMILY_RE.test(baseName),
    major: versionParts[0] ?? 0,
    minor: versionParts[1] ?? 0,
    patch: versionParts[2] ?? 0,
    unstable: UNSTABLE_TAG_RE.test(canonical),
    tier,
    dateScore,
    mmddScore,
    revScore,
    hasDateOrRev,
  };
}

function compareModelRankDesc(a: ParsedModelRank, b: ParsedModelRank): number {
  if (a.legacySubfamily !== b.legacySubfamily) return a.legacySubfamily ? 1 : -1;
  if (a.major !== b.major) return b.major - a.major;
  if (a.minor !== b.minor) return b.minor - a.minor;
  if (a.patch !== b.patch) return b.patch - a.patch;
  if (a.unstable !== b.unstable) return a.unstable ? 1 : -1;
  if (a.tier !== b.tier) return b.tier - a.tier;
  if (a.hasDateOrRev !== b.hasDateOrRev) return a.hasDateOrRev ? 1 : -1;
  if (a.dateScore !== b.dateScore) return b.dateScore - a.dateScore;
  if (a.mmddScore !== b.mmddScore) return b.mmddScore - a.mmddScore;
  if (a.revScore !== b.revScore) return b.revScore - a.revScore;
  return 0;
}

function pickBetterSnapshot<T>(
  cur: { item: T; rank: ParsedModelRank },
  cand: { item: T; rank: ParsedModelRank },
): { item: T; rank: ParsedModelRank } {
  // Within the same canonical model (e.g. gpt-5.4 vs gpt-5.4-2026-03-05), prefer the undated alias;
  // if both are dated snapshots, keep the newest snapshot.
  if (cur.rank.hasDateOrRev !== cand.rank.hasDateOrRev) {
    return cand.rank.hasDateOrRev ? cur : cand;
  }
  if (cand.rank.dateScore !== cur.rank.dateScore) {
    return cand.rank.dateScore > cur.rank.dateScore ? cand : cur;
  }
  if (cand.rank.mmddScore !== cur.rank.mmddScore) {
    return cand.rank.mmddScore > cur.rank.mmddScore ? cand : cur;
  }
  if (cand.rank.revScore !== cur.rank.revScore) {
    return cand.rank.revScore > cur.rank.revScore ? cand : cur;
  }
  return cur;
}

export function latestPerFamily<T>(items: readonly T[], getId: (item: T) => string): T[] {
  const chatItems = items.filter((item) => !NON_CHAT_MODEL_RE.test(getId(item)));
  const pool = chatItems.length > 0 ? chatItems : items;
  const out: T[] = [];
  for (const g of groupByModelFamily(pool, getId)) {
    const deduped = new Map<string, { item: T; rank: ParsedModelRank }>();
    for (const item of g.items) {
      const rank = parseModelRank(getId(item));
      const existing = deduped.get(rank.canonicalBase);
      if (!existing) {
        deduped.set(rank.canonicalBase, { item, rank });
      } else {
        deduped.set(rank.canonicalBase, pickBetterSnapshot(existing, { item, rank }));
      }
    }

    const allRanked = [...deduped.values()].sort((a, b) => compareModelRankDesc(a.rank, b.rank));
    const modern = allRanked.filter((x) => !x.rank.legacySubfamily);
    const active = modern.length > 0 ? modern : allRanked;
    const maxMajor = active[0]?.rank.major ?? 0;
    const recent =
      g.family !== "other" && maxMajor >= 2
        ? active.filter((x) => x.rank.major >= maxMajor - 1)
        : active;
    out.push(...recent.slice(0, 3).map((x) => x.item));
  }
  return out;
}

export function parseBulkApiKeys(raw: string): string[] {
  const parts = raw
    .split(/[\r\n,;]+/)
    .map((s) => s.trim())
    .filter(Boolean);
  return [...new Set(parts)];
}

export function isSinkableStrategy(strategy: RouteStrategy): boolean {
  return strategy !== "rotate" && strategy !== "weighted" && strategy !== "manual";
}
