/** 标签的文本形式："env=prod, zone=a"。键值去掉首尾空白；没有 = 的项或空键无效。 */
export function parseLabels(text: string): { labels: Record<string, string>; invalid: string[] } {
  const labels: Record<string, string> = {};
  const invalid: string[] = [];
  for (const raw of text.split(/[,\n]/)) {
    const item = raw.trim();
    if (!item) continue;
    const i = item.indexOf("=");
    const key = i > 0 ? item.slice(0, i).trim() : "";
    if (!key) {
      invalid.push(item);
      continue;
    }
    labels[key] = item.slice(i + 1).trim();
  }
  return { labels, invalid };
}

export function formatLabels(labels: Record<string, unknown>): string {
  return Object.entries(labels)
    .map(([k, v]) => `${k}=${String(v)}`)
    .join(", ");
}
