import type { components } from "@opengent/sdk";

type ValueRef = components["schemas"]["SecretValueRef"];

/** 与后端 domain.ValidCapabilityName 一致：Skill、MCP 与插件名为 1–64 个小写字母、数字或连字符，以字母或数字开头。 */
export const CAPABILITY_NAME_RE = /^[a-z0-9][a-z0-9-]{0,63}$/;

/** Skill、MCP 与插件描述的上限（后端按字符计）。 */
export const CAPABILITY_DESCRIPTION_MAX = 500;

/** 环境变量名（domain.ValidEnvName 的格式部分；保留名与保留前缀由后端判定）。 */
const ENV_NAME_RE = /^[A-Z_][A-Z0-9_]{0,127}$/;
/** 请求头名（domain/mcp.go headerNamePattern）。 */
const HEADER_NAME_RE = /^[A-Za-z0-9-]{1,128}$/;
// oxlint-disable-next-line no-control-regex -- 与后端 controlCharPattern 一致，拒绝控制字符。
const CONTROL_RE = /[\x00-\x1f\x7f]/;

/**
 * 校验 MCP 的环境变量或请求头（与 domain/mcp.go validValues 一致）：名称格式正确且不重复（不区分大小写），
 * 字面值与密钥引用二选一，字面值不超过 1024 个字符、前缀不超过 32 个字符且都不含控制字符。
 */
export function valueRowsValid(rows: ValueRef[], kind: "env" | "header"): boolean {
  if (rows.length > (kind === "env" ? 50 : 20)) return false;
  const nameRe = kind === "env" ? ENV_NAME_RE : HEADER_NAME_RE;
  const seen = new Set<string>();
  return rows.every((r) => {
    const key = r.name.toLowerCase();
    if (!nameRe.test(r.name) || seen.has(key)) return false;
    seen.add(key);
    const value = r.value ?? "";
    const prefix = r.prefix ?? "";
    if (Boolean(r.secret_id) === (value !== "")) return false;
    if (prefix !== "" && !r.secret_id) return false;
    return value.length <= 1024 && prefix.length <= 32 && !CONTROL_RE.test(value + prefix);
  });
}
