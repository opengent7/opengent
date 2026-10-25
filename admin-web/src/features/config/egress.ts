/** 出站规则的目标：域名（支持 *. 通配）或 IP / CIDR。只做格式检查，元数据地址、私有地址等规则由后端判定。 */
export function classifyTarget(input: string): "domain" | "cidr" | null {
  const v = input.trim();
  if (/^(\d{1,3}\.){3}\d{1,3}(\/\d{1,2})?$/.test(v)) {
    const [ip, bits] = v.split("/");
    const ok =
      ip!.split(".").every((o) => Number(o) <= 255) && (bits === undefined || Number(bits) <= 32);
    return ok ? "cidr" : null;
  }
  if (/^[0-9a-f:]+(\/\d{1,3})?$/i.test(v) && v.includes(":")) return "cidr";
  return validDomainPattern(v) ? "domain" : null;
}

/**
 * 与后端 egress.validDomainPattern 一致：可带 `*.` 前缀；总长不超过 253；每段 1–63 个字母、数字、`-` 或 `_`，
 * 不以 `-` 开头或结尾（允许单段主机名，如 `intranet`）。
 */
function validDomainPattern(input: string): boolean {
  const name = input.toLowerCase().replace(/^\*\./, "");
  if (name === "" || name.length > 253 || name.includes("*")) return false;
  return name
    .split(".")
    .every(
      (label) =>
        label.length >= 1 &&
        label.length <= 63 &&
        !label.startsWith("-") &&
        !label.endsWith("-") &&
        /^[a-z0-9_-]+$/.test(label),
    );
}

/** 私有或本地地址段（提示风险用，最终由后端判定）。 */
export function looksPrivate(cidr: string): boolean {
  return (
    /^(10\.|127\.|169\.254\.|192\.168\.|172\.(1[6-9]|2\d|3[01])\.)/.test(cidr) ||
    /^(fc|fd|fe80)/i.test(cidr)
  );
}

/** "80, 443" → [80, 443]；空表示缺省（80、443）；无效时返回 null。 */
export function parsePorts(text: string): number[] | null {
  const parts = text.split(/[,，\s]+/).filter(Boolean);
  const out = parts.map(Number);
  return out.every((p) => Number.isInteger(p) && p >= 1 && p <= 65535) && out.length <= 32
    ? out
    : null;
}
