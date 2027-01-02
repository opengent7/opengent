import type { components } from "@opengent/sdk";

import { isForbiddenMcpHeader, isReservedEnvName } from "~/features/capabilities/secretFilter";

type ValueRef = components["schemas"]["SecretValueRef"];

export const CAPABILITY_NAME_RE = /^[a-z0-9][a-z0-9-]{0,63}$/;

export const CAPABILITY_DESCRIPTION_MAX = 500;

export function exceedsUtf8ByteLimit(str: string, maxBytes: number): boolean {
  const len = str.length;
  if (len * 3 <= maxBytes) return false;
  if (len > maxBytes) return true;
  let bytes = 0;
  for (let i = 0; i < len; i += 1) {
    const c = str.charCodeAt(i);
    if (c < 0x80) {
      bytes += 1;
    } else if (c < 0x800) {
      bytes += 2;
    } else if (c >= 0xd800 && c <= 0xdbff && i + 1 < len) {
      const next = str.charCodeAt(i + 1);
      if (next >= 0xdc00 && next <= 0xdfff) {
        bytes += 4;
        i += 1;
      } else {
        bytes += 3;
      }
    } else {
      bytes += 3;
    }
    if (bytes > maxBytes) return true;
  }
  return false;
}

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
