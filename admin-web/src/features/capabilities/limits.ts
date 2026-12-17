import type { components } from "@opengent/sdk";

import { isForbiddenMcpHeader, isReservedEnvName } from "~/features/capabilities/secretFilter";

type ValueRef = components["schemas"]["SecretValueRef"];

export const CAPABILITY_NAME_RE = /^[a-z0-9][a-z0-9-]{0,63}$/;

export const CAPABILITY_DESCRIPTION_MAX = 500;

const ENV_NAME_RE = /^[A-Z_][A-Z0-9_]{0,127}$/;
const HEADER_NAME_RE = /^[A-Za-z0-9-]{1,128}$/;
// oxlint-disable-next-line no-control-regex -- 与后端 controlCharPattern 一致，拒绝控制字符。
const CONTROL_RE = /[\x00-\x1f\x7f]/;

export function valueRowsValid(rows: ValueRef[], kind: "env" | "header"): boolean {
  if (rows.length > (kind === "env" ? 50 : 20)) return false;
  const nameRe = kind === "env" ? ENV_NAME_RE : HEADER_NAME_RE;
  const seen = new Set<string>();
  return rows.every((r) => {
    const key = r.name.toLowerCase();
    if (!nameRe.test(r.name) || seen.has(key)) return false;
    if (kind === "header" && isForbiddenMcpHeader(r.name)) return false;
    if (kind === "env" && isReservedEnvName(r.name)) return false;
    seen.add(key);
    const value = r.value ?? "";
    const prefix = r.prefix ?? "";
    if (Boolean(r.secret_id) === (value !== "")) return false;
    if (prefix !== "" && !r.secret_id) return false;
    return value.length <= 1024 && prefix.length <= 32 && !CONTROL_RE.test(value + prefix);
  });
}
