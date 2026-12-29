import path from "node:path";
import { fileURLToPath } from "node:url";

import { describe, expect, it } from "vite-plus/test";

import {
  parallelReactCompilerPlugins,
  parserPluginsForId,
  ReactCompilerWorkerPool,
  resolveWorkerCount,
} from "../../scripts/parallel-react-compiler";

const ADMIN_WEB_DIR = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "../..");

describe("parallelReactCompiler", () => {
  it("selects parser plugins by module extension and query suffix", () => {
    expect(parserPluginsForId("/src/App.tsx")).toEqual(["typescript", "jsx"]);
    expect(parserPluginsForId("/src/routes/index.tsx?tsr-split=component")).toEqual([
      "typescript",
      "jsx",
    ]);
    expect(parserPluginsForId("/src/hooks/useThing.ts")).toEqual(["typescript"]);
    expect(parserPluginsForId("/src/legacy.jsx")).toEqual(["jsx"]);
  });

  it("respects explicit worker count bounds", () => {
    expect(resolveWorkerCount(3)).toBe(3);
    expect(resolveWorkerCount()).toBeGreaterThanOrEqual(1);
    expect(resolveWorkerCount()).toBeLessThanOrEqual(16);
  });

  it("compiles React components in parallel across workers and cleans up cleanly", async () => {
    const pool = new ReactCompilerWorkerPool(ADMIN_WEB_DIR, 2);
    try {
      const sample = `
        export function Greeting({ name }: { name: string }) {
          return <div>{name.toUpperCase()}</div>;
        }
      `;
      const results = await Promise.all([
        pool.transform(sample, path.join(ADMIN_WEB_DIR, "src/A.tsx"), true),
        pool.transform(sample, path.join(ADMIN_WEB_DIR, "src/B.tsx"), false),
      ]);
      expect(results[0]?.code).toContain("react/compiler-runtime");
      expect(results[0]?.map).toBeTruthy();
      expect(results[1]?.code).toContain("react/compiler-runtime");
      expect(results[1]?.map).toBeUndefined();
    } finally {
      await pool.close();
    }
  });

  it("propagates Babel syntax errors without poisoning subsequent jobs", async () => {
    const pool = new ReactCompilerWorkerPool(ADMIN_WEB_DIR, 1);
    try {
      await expect(
        pool.transform("export function Broken( {", path.join(ADMIN_WEB_DIR, "src/Bad.tsx"), false),
      ).rejects.toThrow(/BabelError/);

      const ok = await pool.transform(
        "export function Good() { return <span />; }",
        path.join(ADMIN_WEB_DIR, "src/Good.tsx"),
        false,
      );
      expect(ok?.code).toContain("react/compiler-runtime");
    } finally {
      await pool.close();
    }
  });

  it("creates build-only client plugins with matching transform filters", () => {
    const plugins = parallelReactCompilerPlugins({
      adminDir: ADMIN_WEB_DIR,
      sourceMap: false,
      workerCount: 1,
      rules: [
        {
          name: "test:jsx",
          include: /\.tsx$/,
          exclude: /node_modules/,
          codeFilter: /[A-Z]/,
        },
      ],
    });
    expect(plugins).toHaveLength(1);
    expect(plugins[0]?.apply).toBe("build");
    expect(plugins[0]?.enforce).toBe("pre");
    expect(plugins[0]?.applyToEnvironment({ config: { consumer: "client" } })).toBe(true);
    expect(plugins[0]?.applyToEnvironment({ config: { consumer: "ssr" } })).toBe(false);
  });
});
