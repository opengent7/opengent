import { EventEmitter } from "node:events";
import path from "node:path";
import { fileURLToPath } from "node:url";

import { describe, expect, it } from "vite-plus/test";

import {
  parallelReactCompilerPlugins,
  parserPluginsForId,
  ReactCompilerWorkerPool,
  resolveWorkerCount,
  type ReactCompilerWorkerLike,
} from "../../scripts/parallel-react-compiler";

const ADMIN_WEB_DIR = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "../..");

class FakeWorker extends EventEmitter implements ReactCompilerWorkerLike {
  readonly posted: unknown[] = [];

  postMessage(value: unknown): void {
    this.posted.push(value);
  }

  terminate(): Promise<number> {
    return Promise.resolve(0);
  }
}

describe("parallelReactCompiler", () => {
  it.each([
    ["/src/App.tsx", ["typescript", "jsx"]],
    ["/src/routes/index.tsx?tsr-split=component", ["typescript", "jsx"]],
    ["/src/legacy.jsx", ["typescript", "jsx"]],
    ["/src/legacy.jsx?v=1", ["typescript", "jsx"]],
    ["/src/hooks/useThing.ts", ["typescript"]],
    ["/src/hooks/useThing.ts?v=1", ["typescript"]],
    ["/src/hooks/useThing.mts", ["typescript"]],
    ["/src/hooks/useThing.mts?x", ["typescript"]],
    ["/src/hooks/useThing.cts", ["typescript"]],
    ["/src/hooks/useThing.cts?v=2", ["typescript"]],
    ["/src/hooks/useThing.js", ["typescript"]],
    ["/src/hooks/useThing.js?v=3", ["typescript"]],
    ["/src/hooks/useThing.mjs", ["typescript"]],
    ["/src/hooks/useThing.mjs?v=4", ["typescript"]],
    ["/src/hooks/useThing.cjs", ["typescript"]],
    ["/src/hooks/useThing.cjs?v=5", ["typescript"]],
    ["foo.ts?source=bar.tsx", ["typescript"]],
    ["foo.mts?source=bar.jsx", ["typescript"]],
    ["foo.ts#bar.tsx", ["typescript"]],
    ["foo.tsx?source=bar.ts", ["typescript", "jsx"]],
    ["foo.jsx?source=bar.mts", ["typescript", "jsx"]],
  ])("selects parser plugins for %s", (id, expected) => {
    expect(parserPluginsForId(id)).toEqual(expected);
  });

  it("compiles angle-bracket type assertions on .mts, .cts, and query/hash-suffixed non-JSX modules", async () => {
    const pool = new ReactCompilerWorkerPool(ADMIN_WEB_DIR, 2);
    try {
      const sample = "export function useFoo(x: unknown) { return <string>x; }";
      for (const rel of [
        "src/useFoo.mts",
        "src/useFoo.cts",
        "src/useFoo.mts?x",
        "src/useFoo.ts?source=bar.tsx",
        "src/useFoo.mts?source=bar.jsx",
        "src/useFoo.ts#bar.tsx",
      ]) {
        const result = await pool.transform(sample, path.join(ADMIN_WEB_DIR, rel), false);
        expect(result?.code).toContain("useFoo");
      }

      const jsxSample = "export function Comp() { return <span />; }";
      for (const rel of ["src/Foo.tsx?source=bar.ts", "src/Foo.jsx?source=bar.mts"]) {
        const result = await pool.transform(jsxSample, path.join(ADMIN_WEB_DIR, rel), false);
        expect(result?.code).toContain("react/compiler-runtime");
      }
    } finally {
      await pool.close();
    }
  });

  it("clamps explicit and env worker counts and rejects invalid bounds", () => {
    const prevEnv = process.env.VITE_REACT_COMPILER_WORKERS;
    delete process.env.VITE_REACT_COMPILER_WORKERS;
    try {
      const autoCount = resolveWorkerCount();
      expect(autoCount).toBeGreaterThanOrEqual(1);
      expect(autoCount).toBeLessThanOrEqual(6);

      const cases: readonly (readonly [number | undefined, number])[] = [
        [1, 1],
        [3, 3],
        [16, 16],
        [999, 16],
        [0, autoCount],
        [-4, autoCount],
        [Number.NaN, autoCount],
        [Number.POSITIVE_INFINITY, autoCount],
        [2.5, autoCount],
      ];
      for (const [input, expected] of cases) {
        expect(resolveWorkerCount(input)).toBe(expected);
      }

      process.env.VITE_REACT_COMPILER_WORKERS = "999";
      expect(resolveWorkerCount()).toBe(16);
      process.env.VITE_REACT_COMPILER_WORKERS = "2.5";
      expect(resolveWorkerCount()).toBe(autoCount);
      process.env.VITE_REACT_COMPILER_WORKERS = "0";
      expect(resolveWorkerCount()).toBe(autoCount);
      process.env.VITE_REACT_COMPILER_WORKERS = "-2";
      expect(resolveWorkerCount()).toBe(autoCount);
      process.env.VITE_REACT_COMPILER_WORKERS = "NaN";
      expect(resolveWorkerCount()).toBe(autoCount);
    } finally {
      if (prevEnv === undefined) {
        delete process.env.VITE_REACT_COMPILER_WORKERS;
      } else {
        process.env.VITE_REACT_COMPILER_WORKERS = prevEnv;
      }
    }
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

  it("rejects all queued jobs with zero uncaught exceptions when replacement worker spawn throws synchronously", async () => {
    const uncaught: unknown[] = [];
    const onUncaught = (err: unknown) => {
      uncaught.push(err);
    };
    process.on("uncaughtException", onUncaught);

    let spawnCount = 0;
    let firstWorker: FakeWorker | null = null;
    const pool = new ReactCompilerWorkerPool(ADMIN_WEB_DIR, 1, () => {
      spawnCount += 1;
      if (spawnCount === 1) {
        firstWorker = new FakeWorker();
        return firstWorker;
      }
      const err = new Error("ERR_WORKER_INIT_FAILED: EAGAIN") as Error & { code?: string };
      err.code = "ERR_WORKER_INIT_FAILED";
      throw err;
    });

    try {
      const p1 = pool.transform("export const A = 1;", "/src/A.tsx", false);
      const p2 = pool.transform("export const B = 2;", "/src/B.tsx", false);
      const p3 = pool.transform("export const C = 3;", "/src/C.tsx", false);

      expect(pool.activeWorkerCount).toBe(1);
      expect(pool.queuedCount).toBe(2);
      expect(firstWorker).not.toBeNull();

      firstWorker!.emit("exit", 1);

      const settled = await Promise.allSettled([p1, p2, p3]);
      expect(settled.map((s) => s.status)).toEqual(["rejected", "rejected", "rejected"]);
      expect(settled[0]?.status === "rejected" ? String(settled[0].reason) : "").toMatch(
        /exited unexpectedly/,
      );
      expect(settled[1]?.status === "rejected" ? String(settled[1].reason) : "").toMatch(
        /ERR_WORKER_INIT_FAILED/,
      );
      expect(settled[2]?.status === "rejected" ? String(settled[2].reason) : "").toMatch(
        /ERR_WORKER_INIT_FAILED/,
      );

      expect(pool.queuedCount).toBe(0);
      expect(pool.activeWorkerCount).toBe(0);
      expect(uncaught).toEqual([]);
    } finally {
      process.off("uncaughtException", onUncaught);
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
