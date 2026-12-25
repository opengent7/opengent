import type { ValueRef } from "~/features/capabilities/components/ValueRows";
import { parseSecretRef } from "~/features/capabilities/secretFilter";

export type ParsedMcpServer = {
  name: string;
  kind: "stdio" | "remote";
  command?: string;
  args?: string[];
  env?: Record<string, string>;
  url?: string;
  transport?: "streamable_http" | "sse";
  headers?: Record<string, string>;
  extraFields?: Record<string, unknown>;
};

export function slugifyCapabilityName(raw: string): string {
  const s = raw
    .trim()
    .toLowerCase()
    .replace(/[_.]+/g, "-")
    .replace(/[^a-z0-9-]+/g, "-")
    .replace(/-{2,}/g, "-")
    .replace(/^-+|-+$/g, "");
  return s.slice(0, 64).replace(/-+$/g, "");
}

export function jsonWithoutTrailingCommas(text: string): string {
  const closer = /\s*[}\]]/y;
  const parts: string[] = [];
  let segStart = 0;
  let inString = false;
  let escape = false;
  for (let i = 0; i < text.length; i++) {
    const code = text.charCodeAt(i);
    if (inString) {
      if (escape) escape = false;
      else if (code === 92) escape = true;
      else if (code === 34) inString = false;
      continue;
    }
    if (code === 34) {
      inString = true;
      continue;
    }
    if (code === 44) {
      closer.lastIndex = i + 1;
      if (closer.test(text)) {
        parts.push(text.slice(segStart, i));
        segStart = i + 1;
      }
    }
  }
  if (segStart === 0) return text;
  parts.push(text.slice(segStart));
  return parts.join("");
}

function toStringRecord(v: unknown): Record<string, string> {
  if (!v || typeof v !== "object" || Array.isArray(v)) return {};
  const out: Record<string, string> = {};
  for (const [k, val] of Object.entries(v as Record<string, unknown>)) {
    if (val === undefined || val === null) continue;
    out[k] = String(val);
  }
  return out;
}

const REMOTE_KNOWN_KEYS = new Set([
  "name",
  "type",
  "transport",
  "url",
  "serverUrl",
  "httpUrl",
  "uri",
  "headers",
  "http_headers",
]);

const STDIO_KNOWN_KEYS = new Set(["name", "type", "command", "args", "env", "environment"]);

function collectExtraFields(
  entry: Record<string, unknown>,
  knownKeys: ReadonlySet<string>,
): Record<string, unknown> | undefined {
  const extra: Record<string, unknown> = {};
  for (const [k, val] of Object.entries(entry)) {
    if (!knownKeys.has(k) && val !== undefined) {
      extra[k] = val;
    }
  }
  return Object.keys(extra).length > 0 ? extra : undefined;
}

function parseOneServer(rawName: string, rawEntry: unknown): ParsedMcpServer | null {
  if (!rawEntry || typeof rawEntry !== "object" || Array.isArray(rawEntry)) return null;
  const e = rawEntry as Record<string, unknown>;
  const name = slugifyCapabilityName(rawName);
  const rawUrl = e.url ?? e.serverUrl ?? e.httpUrl ?? e.uri;
  if (typeof rawUrl === "string" && rawUrl.trim() !== "") {
    const url = rawUrl.trim();
    const t = String(e.type ?? e.transport ?? "").toLowerCase();
    const transport: "streamable_http" | "sse" =
      t === "sse" || /\/sse\/?$/i.test(url) ? "sse" : "streamable_http";
    const extraFields = collectExtraFields(e, REMOTE_KNOWN_KEYS);
    return {
      name,
      kind: "remote",
      url,
      transport,
      headers: toStringRecord(e.headers ?? e.http_headers),
      ...(extraFields ? { extraFields } : {}),
    };
  }
  if (e.command !== undefined && e.command !== null) {
    const cmdArr = Array.isArray(e.command) ? e.command.map(String) : [String(e.command)];
    const command = (cmdArr[0] ?? "").trim();
    if (!command) return null;
    const extraArgs = Array.isArray(e.args) ? e.args.map(String) : [];
    const extraFields = collectExtraFields(e, STDIO_KNOWN_KEYS);
    return {
      name,
      kind: "stdio",
      command,
      args: [...cmdArr.slice(1), ...extraArgs],
      env: toStringRecord(e.env ?? e.environment),
      ...(extraFields ? { extraFields } : {}),
    };
  }
  return null;
}

export function parseMcpJson(text: string): ParsedMcpServer[] | null {
  const source = text.trim();
  if (!source) return null;
  let v: unknown;
  try {
    v = JSON.parse(source);
  } catch {
    try {
      v = JSON.parse(jsonWithoutTrailingCommas(source));
    } catch {
      try {
        v = JSON.parse(`{${jsonWithoutTrailingCommas(source).replace(/,\s*$/, "")}}`);
      } catch {
        return null;
      }
    }
  }
  if (!v || typeof v !== "object" || Array.isArray(v)) return null;
  const obj = v as Record<string, unknown>;
  const map = obj.mcpServers ?? obj.servers ?? obj.mcp ?? obj.context_servers ?? null;
  if (map && typeof map === "object" && !Array.isArray(map)) {
    const parsed = Object.entries(map as Record<string, unknown>)
      .map(([n, e]) => parseOneServer(n, e))
      .filter((x): x is ParsedMcpServer => x !== null);
    return parsed.length > 0 ? parsed : null;
  }
  if (obj.command || obj.url || obj.serverUrl || obj.httpUrl || obj.uri) {
    const one = parseOneServer(typeof obj.name === "string" ? obj.name : "", obj);
    return one ? [one] : null;
  }
  const entries = Object.entries(obj).filter(
    ([, e]) =>
      e &&
      typeof e === "object" &&
      !Array.isArray(e) &&
      ("command" in e || "url" in e || "serverUrl" in e || "httpUrl" in e || "uri" in e),
  );
  if (entries.length === 0) return null;
  const parsed = entries
    .map(([n, e]) => parseOneServer(n, e))
    .filter((x): x is ParsedMcpServer => x !== null);
  return parsed.length > 0 ? parsed : null;
}

const SHELL_OP_CHARS = "|;&`<>";
const NEEDS_QUOTING_RE = /[\s"'\\|;&`<>]|\$\(/;

export type CommandSplitResult =
  | { ok: true; command: string; args: string[] }
  | { ok: false; reason: "unclosed_quote" | "shell_operator" };

export function splitCommandLine(line: string): CommandSplitResult {
  const normalized = line.replace(/\\\r?\n/g, " ").trim();
  if (!normalized) return { ok: true, command: "", args: [] };
  const words: string[] = [];
  let cur = "";
  let quote: "'" | '"' | "" = "";
  let hasToken = false;
  for (let i = 0; i < normalized.length; i++) {
    const c = normalized[i]!;
    if (quote) {
      if (c === quote) {
        quote = "";
        continue;
      }
      if (c === "\\" && quote === '"' && i + 1 < normalized.length) {
        i++;
        cur += normalized[i]!;
        continue;
      }
      cur += c;
      continue;
    }
    if (SHELL_OP_CHARS.includes(c) || (c === "$" && normalized[i + 1] === "(")) {
      return { ok: false, reason: "shell_operator" };
    }
    if (/\s/.test(c)) {
      if (hasToken) {
        words.push(cur);
        cur = "";
        hasToken = false;
      }
      continue;
    }
    if (c === "'" || c === '"') {
      quote = c;
      hasToken = true;
      continue;
    }
    if (c === "\\" && i + 1 < normalized.length) {
      i++;
      cur += normalized[i]!;
      hasToken = true;
      continue;
    }
    cur += c;
    hasToken = true;
  }
  if (quote) return { ok: false, reason: "unclosed_quote" };
  if (hasToken) words.push(cur);
  return { ok: true, command: words[0] ?? "", args: words.slice(1) };
}

export function formatCommandLine(command: string, args: readonly string[]): string {
  const parts = [command, ...args].filter((p, i) => i > 0 || p !== "");
  return parts
    .map((p) => {
      if (p === "") return '""';
      if (NEEDS_QUOTING_RE.test(p)) return `"${p.replace(/\\/g, "\\\\").replace(/"/g, '\\"')}"`;
      return p;
    })
    .join(" ");
}

export function canEditAsSingleLine(args: readonly string[]): boolean {
  return args.every((a) => a !== "" && a === a.trim() && !/[\r\n]/.test(a));
}

const EXACT_VERSION_RE = /^v?[0-9]+(?:\.[0-9]+){0,3}(?:[.+-][0-9A-Za-z.-]+)?$/;
const PACKAGE_NAME_RE = /^(@[a-z0-9][a-z0-9._-]*\/)?[A-Za-z0-9][A-Za-z0-9._-]{0,213}$/;

export type DetectedInstall = { type: "npm" | "pypi"; package: string; version: string };

export function detectPackageInstall(
  command: string,
  args: readonly string[],
): DetectedInstall | null {
  const cmd = command.trim();
  if (cmd === "npx") {
    const pkgArg = args.find((a) => a !== "" && !a.startsWith("-"));
    if (!pkgArg) return null;
    const at = pkgArg.lastIndexOf("@");
    if (at <= 0) return null;
    const pkg = pkgArg.slice(0, at);
    const ver = pkgArg.slice(at + 1);
    if (PACKAGE_NAME_RE.test(pkg) && EXACT_VERSION_RE.test(ver)) {
      return { type: "npm", package: pkg, version: ver };
    }
  }
  if (cmd === "uvx") {
    const pkgArg = args.find((a) => a !== "" && !a.startsWith("-"));
    if (!pkgArg) return null;
    const eq = pkgArg.indexOf("==");
    if (eq <= 0) return null;
    const pkg = pkgArg.slice(0, eq);
    const ver = pkgArg.slice(eq + 2);
    if (PACKAGE_NAME_RE.test(pkg) && EXACT_VERSION_RE.test(ver)) {
      return { type: "pypi", package: pkg, version: ver };
    }
  }
  return null;
}

export function formatMcpJson(params: {
  name: string;
  kind: "stdio" | "remote";
  command: string;
  args: readonly string[];
  env: readonly ValueRef[];
  url: string;
  transport: "streamable_http" | "sse";
  headers: readonly ValueRef[];
  secretNamesById: ReadonlyMap<string, string>;
  secretNameCounts?: ReadonlyMap<string, number>;
  extraFields?: Readonly<Record<string, unknown>>;
}): string {
  const renderRows = (rows: readonly ValueRef[]): Record<string, string> => {
    const out: Record<string, string> = {};
    for (const r of rows) {
      const key = r.name.trim();
      if (!key) continue;
      if (r.secret_id) {
        const sName = params.secretNamesById.get(r.secret_id);
        const refToken =
          sName && (params.secretNameCounts?.get(sName) ?? 1) === 1 ? sName : r.secret_id;
        out[key] = `${r.prefix ?? ""}\${secret:${refToken}}`;
      } else {
        out[key] = r.value ?? "";
      }
    }
    return out;
  };
  const key = params.name.trim() || "my-mcp";
  const baseEntry =
    params.kind === "stdio"
      ? {
          type: "stdio",
          command: params.command.trim(),
          args: [...params.args],
          ...(params.env.length > 0 ? { env: renderRows(params.env) } : {}),
        }
      : {
          type: params.transport === "sse" ? "sse" : "http",
          url: params.url.trim(),
          ...(params.headers.length > 0 ? { headers: renderRows(params.headers) } : {}),
        };
  const entry =
    params.extraFields && Object.keys(params.extraFields).length > 0
      ? { ...params.extraFields, ...baseEntry }
      : baseEntry;
  return JSON.stringify({ mcpServers: { [key]: entry } }, null, 2);
}

export function recordToValueRefs(
  record: Record<string, string> | undefined,
  secretsByName: ReadonlyMap<string, string[]>,
  secretIds?: ReadonlySet<string>,
): { rows: ValueRef[]; unresolvedSecretNames: string[]; ambiguousSecretNames: string[] } {
  const rows: ValueRef[] = [];
  const unresolvedSecretNames: string[] = [];
  const ambiguousSecretNames: string[] = [];
  for (const [name, rawValue] of Object.entries(record ?? {})) {
    const ref = parseSecretRef(rawValue);
    if (ref) {
      const matches = secretsByName.get(ref.secretName) ?? [];
      if (matches.length === 1) {
        rows.push({
          name,
          secret_id: matches[0],
          ...(ref.prefix ? { prefix: ref.prefix } : {}),
        });
      } else if (matches.length === 0 && secretIds?.has(ref.secretName)) {
        rows.push({
          name,
          secret_id: ref.secretName,
          ...(ref.prefix ? { prefix: ref.prefix } : {}),
        });
      } else if (matches.length > 1) {
        ambiguousSecretNames.push(ref.secretName);
        rows.push({ name, value: rawValue });
      } else {
        unresolvedSecretNames.push(ref.secretName);
        rows.push({ name, value: rawValue });
      }
    } else {
      rows.push({ name, value: rawValue });
    }
  }
  return { rows, unresolvedSecretNames, ambiguousSecretNames };
}
