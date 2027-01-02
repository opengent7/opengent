import { EventEmitter } from "node:events";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { fileURLToPath } from "node:url";

import { describe, expect, it } from "vite-plus/test";

import {
  normalizeCacheFilename,
  parallelReactCompilerPlugins,
  parserPluginsForId,
  ReactCompilerWorkerPool,
  resolveCacheDir,
  resolveCompilerFingerprint,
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

  it("reuses disk-cached transforms, invalidates on input changes, and recovers from corrupt entries", async () => {
    const cacheDir = fs.mkdtempSync(path.join(os.tmpdir(), "og-rc-cache-"));
    const sample = `
      export function CachedGreeting({ name }: { name: string }) {
        return <div>{name.toUpperCase()}</div>;
      }
    `;
    const fileA = path.join(ADMIN_WEB_DIR, "src/CachedGreeting.tsx");
    const fileB = path.join(ADMIN_WEB_DIR, "src/OtherGreeting.tsx");
    try {
      const firstPool = new ReactCompilerWorkerPool(ADMIN_WEB_DIR, 1, undefined, { cacheDir });
      let firstResult: { code?: string; map?: unknown } | null;
      try {
        firstResult = await firstPool.transform(sample, fileA, false);
        expect(firstResult?.code).toContain("react/compiler-runtime");
      } finally {
        await firstPool.close();
      }

      let spawnCount = 0;
      const secondPool = new ReactCompilerWorkerPool(
        ADMIN_WEB_DIR,
        1,
        () => {
          spawnCount += 1;
          throw new Error("worker should not be spawned on cache hit");
        },
        { cacheDir },
      );
      try {
        const cached = await secondPool.transform(sample, fileA, false);
        expect(cached).toEqual(firstResult);
        expect(spawnCount).toBe(0);

        await expect(secondPool.transform(sample, fileB, false)).rejects.toThrow(
          /worker should not be spawned/,
        );
        expect(spawnCount).toBe(1);
      } finally {
        await secondPool.close();
      }

      for (const bucket of fs.readdirSync(cacheDir)) {
        const bucketDir = path.join(cacheDir, bucket);
        for (const entry of fs.readdirSync(bucketDir)) {
          fs.writeFileSync(path.join(bucketDir, entry), "{corrupt json", "utf8");
        }
      }

      const recoveryPool = new ReactCompilerWorkerPool(ADMIN_WEB_DIR, 1, undefined, { cacheDir });
      try {
        const recovered = await recoveryPool.transform(sample, fileA, false);
        expect(recovered?.code).toEqual(firstResult?.code);
      } finally {
        await recoveryPool.close();
      }

      const prevFlag = process.env.VITE_REACT_COMPILER_CACHE;
      const prevDir = process.env.VITE_REACT_COMPILER_CACHE_DIR;
      try {
        delete process.env.VITE_REACT_COMPILER_CACHE;
        delete process.env.VITE_REACT_COMPILER_CACHE_DIR;
        expect(resolveCacheDir(ADMIN_WEB_DIR)).toBe(
          path.join(ADMIN_WEB_DIR, "node_modules", ".cache", "react-compiler"),
        );
        expect(resolveCacheDir(ADMIN_WEB_DIR, null)).toBeNull();
        process.env.VITE_REACT_COMPILER_CACHE = "0";
        expect(resolveCacheDir(ADMIN_WEB_DIR)).toBeNull();
      } finally {
        if (prevFlag === undefined) delete process.env.VITE_REACT_COMPILER_CACHE;
        else process.env.VITE_REACT_COMPILER_CACHE = prevFlag;
        if (prevDir === undefined) delete process.env.VITE_REACT_COMPILER_CACHE_DIR;
        else process.env.VITE_REACT_COMPILER_CACHE_DIR = prevDir;
      }
    } finally {
      fs.rmSync(cacheDir, { recursive: true, force: true });
    }
  });

  it("disables disk caching when compiler metadata cannot be resolved and isolates node_modules-containing roots", async () => {
    const brokenMetaAdminDir = fs.mkdtempSync(path.join(os.tmpdir(), "og-rc-no-meta-"));
    const cacheDir = fs.mkdtempSync(path.join(os.tmpdir(), "og-rc-isolation-"));
    try {
      fs.mkdirSync(path.join(brokenMetaAdminDir, "node_modules", "babel-plugin-react-compiler"), {
        recursive: true,
      });
      fs.writeFileSync(
        path.join(
          brokenMetaAdminDir,
          "node_modules",
          "babel-plugin-react-compiler",
          "package.json",
        ),
        "{}",
        "utf8",
      );
      expect(resolveCompilerFingerprint(brokenMetaAdminDir)).toBeNull();
      const disabledPool = new ReactCompilerWorkerPool(
        brokenMetaAdminDir,
        1,
        () => new FakeWorker(),
        { cacheDir },
      );
      try {
        expect(disabledPool.isDiskCacheEnabled).toBe(false);
      } finally {
        await disabledPool.close();
      }

      const normalRoot = "/work/admin-web";
      const nmRoot = "/work_node_modules_copy/admin-web";
      expect(normalizeCacheFilename(normalRoot, "/work/admin-web/src/Test.tsx", false)).toBe(
        "src/Test.tsx",
      );
      expect(
        normalizeCacheFilename(nmRoot, "/work_node_modules_copy/admin-web/src/Test.tsx", false),
      ).toBe("/work_node_modules_copy/admin-web/src/Test.tsx");

      const sample = "export function CrossRoot() { return <div>ok</div>; }";
      const fp = resolveCompilerFingerprint(ADMIN_WEB_DIR);
      expect(fp).toBeTruthy();

      const normalPool = new ReactCompilerWorkerPool(ADMIN_WEB_DIR, 1, undefined, { cacheDir });
      try {
        const normalRes = await normalPool.transform(
          sample,
          path.join(ADMIN_WEB_DIR, "src/CrossRoot.tsx"),
          false,
        );
        expect(normalRes?.code).toContain("react/compiler-runtime");

        const nmRes = await normalPool.transform(
          sample,
          "/work_node_modules_copy/admin-web/src/CrossRoot.tsx",
          false,
        );
        expect(nmRes?.code).not.toContain("react/compiler-runtime");
      } finally {
        await normalPool.close();
      }

      let invalidationSpawns = 0;
      const bumpedFingerprintPool = new ReactCompilerWorkerPool(
        ADMIN_WEB_DIR,
        1,
        () => {
          invalidationSpawns += 1;
          throw new Error("expected cache miss on changed compiler fingerprint");
        },
        { cacheDir, fingerprintOverride: `${fp}:changed` },
      );
      try {
        await expect(
          bumpedFingerprintPool.transform(
            sample,
            path.join(ADMIN_WEB_DIR, "src/CrossRoot.tsx"),
            false,
          ),
        ).rejects.toThrow(/expected cache miss/);
        expect(invalidationSpawns).toBe(1);
      } finally {
        await bumpedFingerprintPool.close();
      }
    } finally {
      fs.rmSync(brokenMetaAdminDir, { recursive: true, force: true });
      fs.rmSync(cacheDir, { recursive: true, force: true });
    }
  });
});
