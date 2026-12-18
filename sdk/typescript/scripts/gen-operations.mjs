import { readFileSync, writeFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { parse } from "yaml";

const root = fileURLToPath(new URL("..", import.meta.url));
const spec = parse(
  readFileSync(new URL("../../../server/api/openapi.yaml", import.meta.url), "utf8"),
);

const pascal = (s) =>
  s
    .split(/[-_]/)
    .map((w) => w[0].toUpperCase() + w.slice(1))
    .join("");
const camel = (s) => s[0].toLowerCase() + s.slice(1);
const singular = (w) =>
  w.endsWith("ies")
    ? `${w.slice(0, -3)}y`
    : /(ss|x)es$/.test(w)
      ? w.slice(0, -2)
      : w.replace(/s$/, "");

const namespaces = new Map();
for (const [path, item] of Object.entries(spec.paths)) {
  for (const method of ["get", "post", "put", "patch", "delete"]) {
    const op = item[method];
    if (!op) continue;
    const ok = Object.entries(op.responses ?? {}).find(([code]) => code.startsWith("2"));
    const content = ok?.[1]?.content ?? (ok?.[1]?.$ref ? { "application/json": {} } : undefined);
    if (!ok || (content && !("application/json" in content))) continue;
    const tag = op.tags?.[0] ?? "default";
    const plural = pascal(tag);
    let name = op.operationId;
    for (const noun of [plural, pascal(singular(tag))]) {
      const m = new RegExp(`${noun}(?=[A-Z]|$)`).exec(name);
      const i = m ? m.index : -1;
      if (i > 0) {
        name = camel(name.slice(0, i) + name.slice(i + noun.length)) || name;
        break;
      }
    }
    const ns = camel(plural);
    if (!namespaces.has(ns)) namespaces.set(ns, new Map());
    const methods = namespaces.get(ns);
    if (methods.has(name)) {
      const prev = methods.get(name);
      methods.delete(name);
      methods.set(prev.operationId, prev);
      name = op.operationId;
    }
    methods.set(name, { method, path, operationId: op.operationId });
  }
}

let out =
  "// 由 scripts/gen-operations.mjs 根据 server/api/openapi.yaml 生成，不要手改。\n\nexport const operations = {\n";
for (const ns of [...namespaces.keys()].sort()) {
  out += `  ${ns}: {\n`;
  for (const [name, m] of [...namespaces.get(ns)].sort(([a], [b]) => a.localeCompare(b))) {
    out += `    ${name}: { method: "${m.method}", path: "${m.path}", operationId: "${m.operationId}" },\n`;
  }
  out += "  },\n";
}
out += "} as const;\n";
writeFileSync(`${root}src/gen/operations.ts`, out);

const idempotencyKeyRef = "#/components/parameters/IdempotencyKey";
const idempotent = [];
const publicOps = [];
const refreshCookieOps = [];
for (const [path, item] of Object.entries(spec.paths)) {
  for (const method of ["get", "post", "put", "patch", "delete"]) {
    const op = item[method];
    if (!op) continue;
    if (Array.isArray(op.security) && op.security.length === 0) {
      publicOps.push([method.toUpperCase(), path]);
    }
    const writesRefreshCookie = Object.values(op.responses ?? {}).some((resp) => {
      const desc = resp?.headers?.["Set-Cookie"]?.description;
      return (
        typeof desc === "string" &&
        (desc.includes("__Host-og_refresh") || desc.includes("__Host-og_sso"))
      );
    });
    if (writesRefreshCookie) {
      refreshCookieOps.push([method.toUpperCase(), path]);
    }
    if (method === "get") continue;
    const isLargeBinaryUpload = Boolean(op.requestBody?.content?.["application/gzip"]);
    if (isLargeBinaryUpload) continue;
    const params = [...(op.parameters ?? []), ...(item.parameters ?? [])];
    if (params.some((p) => p.$ref === idempotencyKeyRef))
      idempotent.push([method.toUpperCase(), path]);
  }
}
idempotent.sort(([am, ap], [bm, bp]) => ap.localeCompare(bp) || am.localeCompare(bm));
publicOps.sort(([am, ap], [bm, bp]) => ap.localeCompare(bp) || am.localeCompare(bm));
refreshCookieOps.sort(([am, ap], [bm, bp]) => ap.localeCompare(bp) || am.localeCompare(bm));
writeFileSync(
  `${root}src/gen/idempotency.ts`,
  "// 由 scripts/gen-operations.mjs 根据 server/api/openapi.yaml 生成，不要手改。\n\n" +
    "/** 契约声明了 Idempotency-Key 的写操作（方法与路径模板）：服务端只对这些请求提供幂等重放。 */\n" +
    "export const idempotentWrites: readonly (readonly [string, string])[] = [\n" +
    idempotent.map(([m, p]) => `  ["${m}", "${p}"],\n`).join("") +
    "];\n\n" +
    "/** 契约声明了 security: [] 的公开/无会话操作（方法与路径模板）：401 不触发会话自动刷新或 onSessionExpired。 */\n" +
    "export const publicOperations: readonly (readonly [string, string])[] = [\n" +
    publicOps.map(([m, p]) => `  ["${m}", "${p}"],\n`).join("") +
    "];\n\n" +
    "/** 契约声明通过 Set-Cookie 写入或清除 __Host-og_refresh 的认证操作（方法与路径模板）：串行化防串号。 */\n" +
    "export const refreshCookieOperations: readonly (readonly [string, string])[] = [\n" +
    refreshCookieOps.map(([m, p]) => `  ["${m}", "${p}"],\n`).join("") +
    "];\n",
);

const codes = spec.components.schemas.ErrorCode.enum;
let errOut =
  "// 由 scripts/gen-operations.mjs 根据 server/api/openapi.yaml 的 ErrorCode 生成，不要手改。\n\n";
errOut +=
  "export const ErrorCodes = {\n" +
  codes.map((c) => `  ${c}: "${c}",\n`).join("") +
  "} as const;\n\n";
errOut +=
  "/** 已知的错误码；服务端可能返回更新版本新增的错误码，因此 OpenGentApiError.code 的类型是 string。 */\n";
errOut += "export type ErrorCode = (typeof ErrorCodes)[keyof typeof ErrorCodes];\n";
writeFileSync(`${root}src/gen/errorCodes.ts`, errOut);
