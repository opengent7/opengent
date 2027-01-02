const MODEL_GAPS_RE = /[\s_-]+/g;

function isDigitChar(ch: string): boolean {
  return ch >= "0" && ch <= "9";
}

function isSnapshotDate(s: string): boolean {
  if (!/^\d+$/.test(s)) return false;
  if (s.length === 8 && s.startsWith("20")) {
    const mm = Number(s.slice(4, 6));
    const dd = Number(s.slice(6, 8));
    return mm >= 1 && mm <= 12 && dd >= 1 && dd <= 31;
  }
  if (s.length === 6) {
    const yy = Number(s.slice(0, 2));
    const mm = Number(s.slice(2, 4));
    const dd = Number(s.slice(4, 6));
    return yy >= 23 && yy <= 39 && mm >= 1 && mm <= 12 && dd >= 1 && dd <= 31;
  }
  return false;
}

export function canonicalModelKey(id: string): string {
  let k = id.trim().toLowerCase();
  const slash = k.lastIndexOf("/");
  if (slash >= 0) {
    k = k.slice(slash + 1);
  }
  k = k.replace(MODEL_GAPS_RE, "-").replace(/^-+|-+$/g, "");
  if (k.length >= 3) {
    const chars = Array.from(k);
    for (let i = 1; i + 1 < chars.length; i += 1) {
      const ch = chars[i]!;
      if ((ch === "." || ch === "p") && isDigitChar(chars[i - 1]!) && isDigitChar(chars[i + 1]!)) {
        chars[i] = "-";
      }
    }
    k = chars.join("");
  }
  const sep = Math.max(k.lastIndexOf("-"), k.lastIndexOf("@"));
  if (sep > 0 && isSnapshotDate(k.slice(sep + 1))) {
    k = k.slice(0, sep);
  }
  return k;
}

export function isExplicitModelAlias(backendModel: string, modelSlug: string): boolean {
  const slug = modelSlug.trim();
  const backend = backendModel.trim();
  if (!slug || !backend) return false;
  if (slug.toLowerCase() === backend.toLowerCase()) return false;
  const slugCanon = canonicalModelKey(slug);
  const backendCanon = canonicalModelKey(backend);
  return Boolean(slugCanon && backendCanon && slugCanon !== backendCanon);
}
