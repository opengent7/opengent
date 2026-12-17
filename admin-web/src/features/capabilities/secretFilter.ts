import type { components } from "@opengent/sdk";

type Secret = components["schemas"]["Secret"];
type McpServer = components["schemas"]["McpServer"];

const RESERVED_ENV_NAMES = new Set([
  "PATH",
  "HOME",
  "USER",
  "SHELL",
  "PWD",
  "LANG",
  "TERM",
  "LD_PRELOAD",
  "LD_LIBRARY_PATH",
  "NODE_OPTIONS",
]);

const RESERVED_ENV_PREFIXES = ["OPENGENT_", "T3CODE_", "OG_"] as const;

const MODEL_ENV_NAMES = new Set([
  "ANTHROPIC_BASE_URL",
  "ANTHROPIC_AUTH_TOKEN",
  "ANTHROPIC_API_KEY",
  "ANTHROPIC_MODEL",
  "OPENAI_BASE_URL",
  "OPENAI_API_KEY",
]);

const CREDENTIAL_HEADER_NAMES = new Set([
  "authorization",
  "cookie",
  "proxy-authorization",
  "x-api-key",
  "x-auth-token",
  "api-key",
]);

const FORBIDDEN_MCP_HEADERS = new Set([
  "connection",
  "upgrade",
  "proxy-connection",
  "keep-alive",
  "transfer-encoding",
  "te",
  "trailer",
  "host",
  "content-length",
  "proxy-authorization",
]);

const CREDENTIAL_ENV_KEYWORDS = [
  "SECRET",
  "TOKEN",
  "PASSWORD",
  "PASSWD",
  "API_KEY",
  "APIKEY",
  "ACCESS_KEY",
  "PRIVATE_KEY",
  "CREDENTIAL",
  "COOKIE",
  "AUTH",
] as const;

const CREDENTIAL_ENV_PREFIXES = [
  "sk-",
  "ghp_",
  "gho_",
  "ghu_",
  "ghs_",
  "github_pat_",
  "glpat-",
  "xoxb-",
  "xoxp-",
  "xoxa-",
  "AIza",
  "AKIA",
  "ASIA",
  "ogt_",
  "ogsa_",
  "ogvk.",
  "Bearer ",
  "Basic ",
] as const;

const SENSITIVE_NAME_RE = /(authorization|cookie|token|secret|key|password|passwd|credential)/i;
const SENSITIVE_VALUE_RE = /(^bearer\s+\S|\b(ghp_|github_pat_|sk-|xox[bp]-|AKIA[0-9A-Z]{16}))/i;
const ENV_PLACEHOLDER_RE = /^\$\{(?:env:)?([A-Za-z_][A-Za-z0-9_]*)\}$/;
const SECRET_REF_RE = /^(.*?)\$\{secret:([^}]+)\}$/;
const AUTH_PREFIX_RE = /^(Bearer\s+|Token\s+|Basic\s+)(.+)$/i;

export function isReservedEnvName(name: string): boolean {
  const upper = name.trim().toUpperCase();
  if (!upper) return false;
  if (RESERVED_ENV_NAMES.has(upper) || MODEL_ENV_NAMES.has(upper)) return true;
  return RESERVED_ENV_PREFIXES.some((p) => upper.startsWith(p));
}

export function isForbiddenMcpHeader(name: string): boolean {
  return FORBIDDEN_MCP_HEADERS.has(name.trim().toLowerCase());
}

export function isCredentialHeaderName(name: string): boolean {
  return CREDENTIAL_HEADER_NAMES.has(name.trim().toLowerCase());
}

export function isCredentialMcpEnv(name: string, value: string): boolean {
  const upper = name.trim().toUpperCase();
  if (CREDENTIAL_ENV_KEYWORDS.some((kw) => upper.includes(kw))) return true;
  const trimmed = value.trim();
  return CREDENTIAL_ENV_PREFIXES.some((prefix) => trimmed.startsWith(prefix));
}

function projectAllowed(
  allowedProjectIds: readonly string[] | undefined,
  projectId?: string,
): boolean {
  if (!allowedProjectIds || allowedProjectIds.length === 0) return true;
  return Boolean(projectId && allowedProjectIds.includes(projectId));
}

/**
 * Collects secret IDs referenced by Gateway-proxied remote MCP servers so Git token selectors
 * can hide them upfront (matching backend `gatewayMcpSecretSet`).
 */
export function gatewayMcpSecretIds(mcps: readonly McpServer[] | undefined): Set<string> {
  const ids = new Set<string>();
  for (const m of mcps ?? []) {
    if (m.kind !== "remote" || m.delivery_mode !== "gateway") continue;
    for (const h of m.remote?.headers ?? []) {
      if (h.secret_id) ids.add(h.secret_id);
    }
    if (m.remote?.builtin_web_search?.secret_id) {
      ids.add(m.remote.builtin_web_search.secret_id);
    }
    if (m.remote?.oauth?.client_secret_id) {
      ids.add(m.remote.oauth.client_secret_id);
    }
  }
  return ids;
}

/**
 * Matches backend `referencedSecret` for MCP env/header values:
 * excludes `api_key` (model providers only), `file` (mounted files), and user-scoped secrets,
 * and respects `allowed_project_ids` / `project_id` scoping and optional `excludeIds`.
 */
export function filterMcpSecrets(
  secrets: readonly Secret[] | undefined,
  opts?: { scope?: "tenant" | "project"; projectId?: string; excludeIds?: ReadonlySet<string> },
): Secret[] {
  const scope = opts?.scope ?? (opts?.projectId ? "project" : "tenant");
  const projectId = opts?.projectId;
  const excludeIds = opts?.excludeIds;
  return (secrets ?? []).filter((s) => {
    if (excludeIds?.has(s.id)) return false;
    if (s.type !== "env") return false;
    const secScope = s.scope ?? "tenant";
    if (secScope === "tenant") {
      if (scope === "tenant") return !s.allowed_project_ids || s.allowed_project_ids.length === 0;
      return projectAllowed(s.allowed_project_ids, projectId);
    }
    if (secScope === "project") {
      return scope === "project" && Boolean(projectId) && s.project_id === projectId;
    }
    return false;
  });
}

/**
 * Matches backend `gitToken` for Git repo tokens:
 * excludes `api_key`, Gateway MCP secrets, reserved/model env names, and disallowed project secrets;
 * allows tenant, target project, and user-scoped secrets, and preserves an already-selected legacy secret ID.
 */
export function filterGitTokenSecrets(
  secrets: readonly Secret[] | undefined,
  opts?: {
    scope?: "tenant" | "project";
    projectId?: string;
    preserveId?: string;
    excludeIds?: ReadonlySet<string>;
  },
): Secret[] {
  const scope = opts?.scope ?? (opts?.projectId ? "project" : "tenant");
  const projectId = opts?.projectId;
  const preserveId = opts?.preserveId;
  const excludeIds = opts?.excludeIds;
  return (secrets ?? []).filter((s) => {
    if (preserveId && s.id === preserveId) return true;
    if (excludeIds?.has(s.id)) return false;
    if (s.type === "api_key") return false;
    if (s.type === "env" && s.env_name && isReservedEnvName(s.env_name)) return false;
    const secScope = s.scope ?? "tenant";
    if (secScope === "user") return true;
    if (secScope === "tenant") {
      return scope === "tenant" || projectAllowed(s.allowed_project_ids, projectId);
    }
    if (secScope === "project") {
      return scope === "project" && Boolean(projectId) && s.project_id === projectId;
    }
    return false;
  });
}

export type CredentialSeverity = "none" | "warn" | "block";

/**
 * Classifies a plaintext literal value in an MCP header or env row:
 * - `"block"` for credential headers (matching backend `IsCredentialMCPHeader`), credential-like
 *   stdio env vars (matching backend `IsCredentialMCPEnv`), or unresolved `${VAR}` placeholder strings.
 * - `"warn"` for other headers with secret-like names or values matching common token prefixes.
 */
export function detectSensitiveCredential(
  name: string,
  value: string,
  kind: "header" | "env",
): CredentialSeverity {
  const trimmed = value.trim();
  if (!trimmed) return "none";
  if (ENV_PLACEHOLDER_RE.test(trimmed)) return "block";
  if (kind === "header" && isCredentialHeaderName(name)) return "block";
  if (kind === "env" && isCredentialMcpEnv(name, trimmed)) return "block";
  if (SENSITIVE_VALUE_RE.test(trimmed)) return "warn";
  if (SENSITIVE_NAME_RE.test(name.trim())) return "warn";
  return "none";
}

export function isEnvPlaceholder(value: string): boolean {
  return ENV_PLACEHOLDER_RE.test(value.trim());
}

export function parseSecretRef(value: string): { prefix: string; secretName: string } | null {
  const m = SECRET_REF_RE.exec(value.trim());
  if (!m) return null;
  return { prefix: m[1] ?? "", secretName: (m[2] ?? "").trim() };
}

export function splitAuthPrefix(value: string): { prefix: string; rawSecret: string } {
  const m = AUTH_PREFIX_RE.exec(value.trim());
  if (!m) return { prefix: "", rawSecret: value.trim() };
  return { prefix: m[1] ?? "", rawSecret: (m[2] ?? "").trim() };
}

export function suggestSecretNames(
  serverName: string,
  fieldName: string,
): { secretName: string; envName: string } {
  const cleanPart = (s: string) =>
    s
      .toLowerCase()
      .replace(/[^a-z0-9-]+/g, "-")
      .replace(/^-+|-+$/g, "");
  const baseName =
    [cleanPart(serverName), cleanPart(fieldName)].filter(Boolean).join("-") || "mcp-secret";
  const secretName = baseName.slice(0, 64).replace(/-+$/g, "") || "mcp-secret";

  let envName = `${serverName}_${fieldName}`
    .toUpperCase()
    .replace(/[^A-Z0-9_]+/g, "_")
    .replace(/^_+/, "")
    .replace(/^([0-9])/, "MCP_$1");
  if (!envName || isReservedEnvName(envName)) {
    envName = `MCP_${envName || "TOKEN"}`;
  }
  envName = envName.slice(0, 128);
  return { secretName, envName };
}
