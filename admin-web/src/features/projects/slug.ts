/** 从名称生成项目 slug 建议：小写字母、数字与连字符（非 ASCII 字符去掉，结果为空时由用户填写）。 */
export function suggestSlug(name: string): string {
  return name
    .normalize("NFKD")
    .toLowerCase()
    .replace(/[^a-z0-9]+/g, "-")
    .replace(/^-+|-+$/g, "")
    .slice(0, 63);
}

/** 与后端 domain.ValidateProjectSlug 一致：1–63 个小写字母、数字与连字符，以字母或数字开头。 */
export const SLUG_PATTERN = /^[a-z0-9][a-z0-9-]{0,62}$/;
