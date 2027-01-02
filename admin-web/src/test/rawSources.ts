import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

export interface ReadRawSourcesOptions {
  dir?: string;
  extensions: readonly string[];
  exclude?: (relPath: string) => boolean;
}

function toRelativeKey(callerDir: string, fullPath: string): string {
  const rel = path.relative(callerDir, fullPath).split(path.sep).join("/");
  if (rel.startsWith("./") || rel.startsWith("../")) {
    return rel;
  }
  return `./${rel}`;
}

export function readRawSources(
  callerMetaUrl: string,
  options: ReadRawSourcesOptions,
): Record<string, string> {
  const callerDir = path.dirname(fileURLToPath(callerMetaUrl));
  const targetDir = path.resolve(callerDir, options.dir ?? ".");
  const out: Record<string, string> = {};
  const activeDirs = new Set<string>();

  function safeRealpath(p: string): string | null {
    try {
      return fs.realpathSync(p);
    } catch {
      return null;
    }
  }

  function walk(absDir: string): void {
    const realDir = safeRealpath(absDir);
    if (!realDir || activeDirs.has(realDir)) return;
    activeDirs.add(realDir);
    try {
      const entries = fs.readdirSync(absDir, { withFileTypes: true });
      for (const entry of entries) {
        if (entry.name.startsWith(".") || entry.name === "node_modules") continue;
        const fullPath = path.join(absDir, entry.name);
        let isDir = entry.isDirectory();
        let isFile = entry.isFile();
        if (entry.isSymbolicLink()) {
          try {
            const st = fs.statSync(fullPath);
            isDir = st.isDirectory();
            isFile = st.isFile();
          } catch {
            continue;
          }
        }
        if (isDir) {
          walk(fullPath);
          continue;
        }
        if (!isFile) continue;
        if (!options.extensions.some((ext) => entry.name.endsWith(ext))) continue;
        const rel = toRelativeKey(callerDir, fullPath);
        if (options.exclude?.(rel)) continue;
        out[rel] = fs.readFileSync(fullPath, "utf8");
      }
    } finally {
      activeDirs.delete(realDir);
    }
  }

  walk(targetDir);
  return Object.fromEntries(Object.entries(out).sort(([a], [b]) => (a < b ? -1 : a > b ? 1 : 0)));
}

export interface ReadJsonSourcesOptions {
  exclude?: (relPath: string) => boolean;
}

export function readJsonSources<T = Record<string, unknown>>(
  callerMetaUrl: string,
  dir: string,
  options: ReadJsonSourcesOptions = {},
): Record<string, T> {
  const raw = readRawSources(callerMetaUrl, {
    dir,
    extensions: [".json"],
    exclude: options.exclude,
  });
  return Object.fromEntries(
    Object.entries(raw).map(([key, content]) => [key, JSON.parse(content) as T]),
  );
}
