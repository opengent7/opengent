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
  if (/^(\*\.)?([a-z0-9]([a-z0-9-]*[a-z0-9])?\.)+[a-z]{2,}$/i.test(v)) return "domain";
  return null;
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
