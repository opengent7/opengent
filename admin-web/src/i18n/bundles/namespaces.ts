export type LocaleMessages = Record<string, Record<string, unknown>>;

export function toNamespaces(files: Record<string, Record<string, unknown>>): LocaleMessages {
  const messages: LocaleMessages = {};
  for (const [path, content] of Object.entries(files)) {
    const file = path.slice(path.lastIndexOf("/") + 1);
    messages[file.replace(/\.json$/, "")] = content;
  }
  return messages;
}
