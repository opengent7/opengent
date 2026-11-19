export type LocaleMessages = Record<string, Record<string, unknown>>;

/** 把 `import.meta.glob` 的结果（路径 → 文案）整理成 i18next 的命名空间：文件名就是命名空间名。 */
export function toNamespaces(files: Record<string, Record<string, unknown>>): LocaleMessages {
  const messages: LocaleMessages = {};
  for (const [path, content] of Object.entries(files)) {
    const file = path.slice(path.lastIndexOf("/") + 1);
    messages[file.replace(/\.json$/, "")] = content;
  }
  return messages;
}
