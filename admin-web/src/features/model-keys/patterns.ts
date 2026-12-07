export const MAX_MODEL_PATTERNS = 20;
const MAX_PATTERN_LENGTH = 128;

export function parseModelPatterns(text: string): string[] | null {
  const out = [...new Set(text.split(/[\s,]+/).filter(Boolean))];
  if (out.length > MAX_MODEL_PATTERNS) return null;
  return out.every((p) => p.length <= MAX_PATTERN_LENGTH && validMatchPattern(p)) ? out : null;
}

function validMatchPattern(p: string): boolean {
  const chars = [...p];
  let i = 0;
  const esc = (): string | null => {
    let c = chars[i];
    if (c === undefined || c === "-" || c === "]") return null;
    if (c === "\\") {
      i++;
      c = chars[i];
      if (c === undefined) return null;
    }
    i++;
    return c;
  };
  for (; i < chars.length; i++) {
    if (chars[i] === "\\") {
      if (++i >= chars.length) return false;
    } else if (chars[i] === "[") {
      i++;
      if (chars[i] === "^") i++;
      for (let n = 0; !(chars[i] === "]" && n > 0); n++) {
        const lo = esc();
        if (lo === null) return false;
        if (chars[i] === "-") {
          i++;
          const hi = esc();
          if (hi === null) return false;
        }
      }
    }
  }
  return true;
}
