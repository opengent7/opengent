/** 与后端 domain.NormalizeModelPatterns 一致：去重后最多 20 个，每个最多 128 个字符，并且是合法的 path.Match 模式。 */
export const MAX_MODEL_PATTERNS = 20;
const MAX_PATTERN_LENGTH = 128;

/** "claude-*, gpt-5" → ["claude-*", "gpt-5"]（逗号或空白分隔，去重）；不符合后端规则时返回 null。 */
export function parseModelPatterns(text: string): string[] | null {
  const out = [...new Set(text.split(/[\s,]+/).filter(Boolean))];
  if (out.length > MAX_MODEL_PATTERNS) return null;
  return out.every((p) => p.length <= MAX_PATTERN_LENGTH && validMatchPattern(p)) ? out : null;
}

/** path.Match 的语法检查（与 Go 的 path.Match 相同）：`\` 不能在末尾；字符类 `[...]` 必须闭合、不为空，未转义的 `-` 只能用作范围。 */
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
