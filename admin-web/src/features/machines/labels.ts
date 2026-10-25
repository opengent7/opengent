/** 与后端 service/target.go labelsJSON 一致：最多 50 个标签，键 1–63 个字符且不含空白，值最多 255 个字符。 */
export const MAX_LABELS = 50;
const MAX_KEY = 63;
const MAX_VALUE = 255;

/**
 * 标签的文本形式："env=prod, zone=a"。键值去掉首尾空白；没有 = 的项、空键、含空白或超长的键、超长的值，
 * 以及超过 50 个之后的项都无效。
 */
export function parseLabels(text: string): { labels: Record<string, string>; invalid: string[] } {
  const labels: Record<string, string> = {};
  const invalid: string[] = [];
  for (const raw of text.split(/[,\n]/)) {
    const item = raw.trim();
    if (!item) continue;
    const i = item.indexOf("=");
    const key = i > 0 ? item.slice(0, i).trim() : "";
    const value = item.slice(i + 1).trim();
    const fits = key in labels || Object.keys(labels).length < MAX_LABELS;
    if (!key || key.length > MAX_KEY || /\s/.test(key) || value.length > MAX_VALUE || !fits) {
      invalid.push(item);
      continue;
    }
    labels[key] = value;
  }
  return { labels, invalid };
}

export function formatLabels(labels: Record<string, unknown>): string {
  return Object.entries(labels)
    .map(([k, v]) => `${k}=${String(v)}`)
    .join(", ");
}
