import { createHash } from "node:crypto";
import fs from "node:fs";
import { createRequire } from "node:module";
import os from "node:os";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { Worker } from "node:worker_threads";

import { describe, expect, it } from "vite-plus/test";

type BailoutRecord = {
  file: string;
  line: number;
  kind: string;
  reason: string;
};

type FileBailoutEntry = {
  sha256: string;
  compiledCount: number;
  bailouts: BailoutRecord[];
};

type BailoutCachePayload = {
  versionKey: string;
  files: Record<string, FileBailoutEntry>;
};

type WorkerResult = {
  entries: Record<string, FileBailoutEntry>;
};

const ADMIN_WEB_DIR = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..");
const SRC_DIR = path.join(ADMIN_WEB_DIR, "src");
const BAILOUT_CACHE_PATH = path.join(
  ADMIN_WEB_DIR,
  "node_modules",
  ".cache",
  "react-compiler-bailouts-v1.json",
);
const MAX_BAILOUT_WORKERS = 4;

type AllowlistEntry = {
  file: string;
  kind: string;
  reason: string;
  count: number;
};

const ALLOWED_BAILOUTS: readonly AllowlistEntry[] = [];

function bailoutSignature(b: { file: string; kind: string; reason: string }): string {
  return `${b.file}::${b.kind}::${b.reason}`;
}

function findUnexpectedBailouts(
  bailouts: readonly BailoutRecord[],
  allowlist: readonly AllowlistEntry[],
): string[] {
  const remaining = new Map<string, number>();
  for (const entry of allowlist) {
    const sig = bailoutSignature(entry);
    remaining.set(sig, (remaining.get(sig) ?? 0) + entry.count);
  }
  const unexpected: string[] = [];
  for (const b of bailouts) {
    const sig = bailoutSignature(b);
    const left = remaining.get(sig) ?? 0;
    if (left > 0) {
      remaining.set(sig, left - 1);
    } else {
      unexpected.push(`${b.file}:${b.line} [${b.kind}] ${b.reason}`);
    }
  }
  return unexpected;
}

function collectSourceFiles(dir: string): string[] {
  const out: string[] = [];
  for (const entry of fs.readdirSync(dir, { withFileTypes: true })) {
    const full = path.join(dir, entry.name);
    if (entry.isDirectory()) {
      out.push(...collectSourceFiles(full));
    } else if (
      /\.(ts|tsx)$/.test(entry.name) &&
      !/\.test\.(ts|tsx)$/.test(entry.name) &&
      entry.name !== "routeTree.gen.ts"
    ) {
      out.push(full);
    }
  }
  return out;
}

const NON_REACT_TS_SKIP_RE =
  /\buse[A-Z]|["']use memo["']|createElement|\bReact\.|\bforwardRef\b|\bmemo\(/;

const WORKER_SCRIPT = `
const { createHash } = require("node:crypto");
const fs = require("node:fs");
const path = require("node:path");
const { createRequire } = require("node:module");
const { parentPort, workerData } = require("node:worker_threads");

const { baseDir, adminDir, items, skipPattern } = workerData;
const reactTsRe = new RegExp(skipPattern);
const adminReq = createRequire(path.join(adminDir, "package.json"));
const rolldownBabelEntry = adminReq.resolve("@rolldown/plugin-babel");
const babelReq = createRequire(rolldownBabelEntry);
const { transformSync } = babelReq("@babel/core");
const reactCompiler = adminReq("babel-plugin-react-compiler");

const entries = {};

for (const item of items) {
  const { file, rel, raw } = item;
  const buf = raw ? Buffer.from(raw) : fs.readFileSync(file);
  const actualSha = createHash("sha256").update(buf).digest("hex");
  const code = buf.toString("utf8");
  const fileBailouts = [];
  let fileCompiledCount = 0;

  if (!file.endsWith(".ts") || reactTsRe.test(code)) {
    transformSync(code, {
      filename: file,
      babelrc: false,
      configFile: false,
      ast: false,
      code: false,
      parserOpts: { plugins: ["typescript", "jsx"] },
      plugins: [
        [
          reactCompiler,
          {
            logger: {
              logEvent(_filename, event) {
                if (event.kind === "CompileSuccess") {
                  fileCompiledCount += 1;
                } else if (event.kind === "CompileError" || event.kind === "CompileSkip") {
                  const loc = event.detail?.loc?.start ?? event.fnLoc?.start;
                  fileBailouts.push({
                    file: rel,
                    line: loc?.line ?? 0,
                    kind: event.kind,
                    reason:
                      event.detail?.reason ?? event.reason ?? event.detail?.description ?? "",
                  });
                }
              },
            },
          },
        ],
      ],
    });
  }

  entries[rel] = {
    sha256: actualSha,
    compiledCount: fileCompiledCount,
    bailouts: fileBailouts,
  };
}

parentPort.postMessage({ entries });
`;

function computeCacheVersionKey(adminDir = ADMIN_WEB_DIR): string {
  const adminReq = createRequire(path.join(adminDir, "package.json"));
  const rolldownBabelEntry = adminReq.resolve("@rolldown/plugin-babel");
  const babelReq = createRequire(rolldownBabelEntry);
  const babelCoreEntry = babelReq.resolve("@babel/core");
  const babelCoreReq = createRequire(babelCoreEntry);
  const babelPkg = babelReq("@babel/core/package.json") as { version?: string };
  const babelParserPkg = babelCoreReq("@babel/parser/package.json") as { version?: string };
  const compilerPkg = adminReq("babel-plugin-react-compiler/package.json") as { version?: string };
  const workerScriptSha256 = createHash("sha256").update(WORKER_SCRIPT).digest("hex");
  return JSON.stringify({
    schema: 2,
    babel: babelPkg.version ?? "unknown",
    babelParser: babelParserPkg.version ?? "unknown",
    compiler: compilerPkg.version ?? "unknown",
    workerScriptSha256,
    skipPattern: NON_REACT_TS_SKIP_RE.source,
    node: process.version,
  });
}

function isValidBailoutRecord(value: unknown, expectedRel: string): value is BailoutRecord {
  if (!value || typeof value !== "object") return false;
  const r = value as Record<string, unknown>;
  return (
    r.file === expectedRel &&
    typeof r.line === "number" &&
    Number.isInteger(r.line) &&
    r.line >= 0 &&
    typeof r.kind === "string" &&
    typeof r.reason === "string"
  );
}

function isValidCacheEntry(value: unknown, expectedRel: string): value is FileBailoutEntry {
  if (!value || typeof value !== "object") return false;
  const e = value as Record<string, unknown>;
  return (
    typeof e.sha256 === "string" &&
    /^[0-9a-f]{64}$/.test(e.sha256) &&
    typeof e.compiledCount === "number" &&
    Number.isInteger(e.compiledCount) &&
    e.compiledCount >= 0 &&
    Array.isArray(e.bailouts) &&
    e.bailouts.every((b) => isValidBailoutRecord(b, expectedRel))
  );
}

function readBailoutCache(
  cachePath: string,
  expectedVersionKey: string,
): Map<string, FileBailoutEntry> {
  const entries = new Map<string, FileBailoutEntry>();
  try {
    const raw = fs.readFileSync(cachePath, "utf8");
    const parsed = JSON.parse(raw) as Partial<BailoutCachePayload>;
    if (
      !parsed ||
      parsed.versionKey !== expectedVersionKey ||
      !parsed.files ||
      typeof parsed.files !== "object"
    ) {
      return entries;
    }
    for (const [rel, entry] of Object.entries(parsed.files)) {
      if (isValidCacheEntry(entry, rel)) {
        entries.set(rel, entry);
      }
    }
  } catch {
    return entries;
  }
  return entries;
}

function writeBailoutCache(
  cachePath: string,
  versionKey: string,
  entries: ReadonlyMap<string, FileBailoutEntry>,
): void {
  const sortedFiles: Record<string, FileBailoutEntry> = {};
  for (const rel of [...entries.keys()].sort()) {
    sortedFiles[rel] = entries.get(rel)!;
  }
  const payload: BailoutCachePayload = { versionKey, files: sortedFiles };
  const dir = path.dirname(cachePath);
  const tmpPath = `${cachePath}.${process.pid}.${Date.now()}.${Math.random().toString(16).slice(2)}.tmp`;
  try {
    fs.mkdirSync(dir, { recursive: true });
    fs.writeFileSync(tmpPath, JSON.stringify(payload), "utf8");
    fs.renameSync(tmpPath, cachePath);
  } catch {
    try {
      fs.rmSync(tmpPath, { force: true });
    } catch {
      return;
    }
  }
}

type PendingScanItem = {
  file: string;
  rel: string;
  raw?: Uint8Array;
};

async function scanFilesForBailouts(
  files: readonly string[],
  options?: {
    baseDir?: string;
    cachePath?: string | null;
    versionKey?: string;
    disableCache?: boolean;
    deferWorkerRead?: boolean;
    onBeforeWorkers?: () => void;
  },
): Promise<{
  bailouts: BailoutRecord[];
  compiledCount: number;
  cacheHits: number;
  compiledFiles: number;
}> {
  const baseDir = options?.baseDir ?? ADMIN_WEB_DIR;
  const cacheDisabled = options?.disableCache ?? process.env.OPENGENT_NO_BAILOUT_CACHE === "1";
  const cachePath =
    cacheDisabled || options?.cachePath === null
      ? null
      : (options?.cachePath ?? BAILOUT_CACHE_PATH);
  const versionKey = options?.versionKey ?? computeCacheVersionKey(ADMIN_WEB_DIR);
  const cached = cachePath
    ? readBailoutCache(cachePath, versionKey)
    : new Map<string, FileBailoutEntry>();

  const finalEntries = new Map<string, FileBailoutEntry>();
  const pending: PendingScanItem[] = [];
  let cacheHits = 0;

  for (const file of files) {
    const rel = path.relative(baseDir, file).split(path.sep).join("/");
    const raw = fs.readFileSync(file);
    const sha256 = createHash("sha256").update(raw).digest("hex");
    const hit = cached.get(rel);
    if (hit && hit.sha256 === sha256) {
      finalEntries.set(rel, hit);
      cacheHits += 1;
    } else {
      pending.push(options?.deferWorkerRead ? { file, rel } : { file, rel, raw });
    }
  }

  options?.onBeforeWorkers?.();

  if (pending.length > 0) {
    const workerCount = Math.max(
      1,
      Math.min(os.availableParallelism(), MAX_BAILOUT_WORKERS, pending.length),
    );
    const buckets: PendingScanItem[][] = Array.from({ length: workerCount }, () => []);
    for (let i = 0; i < pending.length; i++) {
      buckets[i % workerCount]!.push(pending[i]!);
    }

    const workers: Worker[] = [];
    let results: WorkerResult[];
    try {
      results = await Promise.all(
        buckets.map(
          (bucket) =>
            new Promise<WorkerResult>((resolve, reject) => {
              const worker = new Worker(WORKER_SCRIPT, {
                eval: true,
                workerData: {
                  baseDir,
                  adminDir: ADMIN_WEB_DIR,
                  items: bucket,
                  skipPattern: NON_REACT_TS_SKIP_RE.source,
                },
              });
              workers.push(worker);
              let settled = false;
              worker.on("message", (msg: WorkerResult) => {
                if (!settled) {
                  settled = true;
                  resolve(msg);
                }
              });
              worker.on("error", (err) => {
                if (!settled) {
                  settled = true;
                  reject(err);
                }
              });
              worker.on("exit", (code) => {
                if (!settled) {
                  settled = true;
                  reject(
                    new Error(
                      `React Compiler worker exited before posting result (exit code ${code})`,
                    ),
                  );
                }
              });
            }),
        ),
      );
    } finally {
      await Promise.allSettled(workers.map((worker) => worker.terminate()));
    }

    for (const r of results) {
      for (const [rel, entry] of Object.entries(r.entries)) {
        finalEntries.set(rel, entry);
      }
    }
  }

  if (cachePath && (pending.length > 0 || cached.size !== finalEntries.size)) {
    writeBailoutCache(cachePath, versionKey, finalEntries);
  }

  const bailouts: BailoutRecord[] = [];
  let compiledCount = 0;
  for (const entry of finalEntries.values()) {
    bailouts.push(...entry.bailouts);
    compiledCount += entry.compiledCount;
  }
  bailouts.sort((a, b) => a.file.localeCompare(b.file) || a.line - b.line);
  return { bailouts, compiledCount, cacheHits, compiledFiles: pending.length };
}

function scanSnippetForBailouts(code: string, filename = "Snippet.tsx"): BailoutRecord[] {
  const adminReq = createRequire(path.join(ADMIN_WEB_DIR, "package.json"));
  const rolldownBabelEntry = adminReq.resolve("@rolldown/plugin-babel");
  const babelReq = createRequire(rolldownBabelEntry);
  const babelCore = babelReq("@babel/core") as {
    transformSync: (source: string, opts: Record<string, unknown>) => unknown;
  };
  const reactCompiler = adminReq("babel-plugin-react-compiler") as unknown;
  const bailouts: BailoutRecord[] = [];

  babelCore.transformSync(code, {
    filename,
    babelrc: false,
    configFile: false,
    ast: false,
    code: false,
    parserOpts: { plugins: ["typescript", "jsx"] },
    plugins: [
      [
        reactCompiler,
        {
          logger: {
            logEvent(
              _filename: string,
              event: {
                kind: string;
                fnLoc?: { start?: { line?: number } };
                detail?: {
                  loc?: { start?: { line?: number } };
                  reason?: string;
                  description?: string;
                };
                reason?: string;
              },
            ) {
              if (event.kind === "CompileError" || event.kind === "CompileSkip") {
                const loc = event.detail?.loc?.start ?? event.fnLoc?.start;
                bailouts.push({
                  file: filename,
                  line: loc?.line ?? 0,
                  kind: event.kind,
                  reason: event.detail?.reason ?? event.reason ?? event.detail?.description ?? "",
                });
              }
            },
          },
        },
      ],
    ],
  });
  return bailouts;
}

describe("React Compiler bailout guard", () => {
  it("detects inline try...finally bailouts and rejects new/excess bailouts even in allowlisted files", () => {
    const badComponent = `
      export function Broken({ run }: { run: () => Promise<void> }) {
        const handleClick = async () => {
          try {
            await run();
          } finally {
            console.log("done");
          }
        };
        return <button onClick={handleClick}>Run</button>;
      }
    `;
    const bailouts = scanSnippetForBailouts(badComponent);
    expect(bailouts.length).toBeGreaterThan(0);

    const sampleAllowlist: readonly AllowlistEntry[] = [
      {
        file: "src/components/DataTable.tsx",
        kind: "CompileError",
        reason: "Use of incompatible library",
        count: 1,
      },
    ];
    expect(
      findUnexpectedBailouts(
        [
          {
            file: "src/components/DataTable.tsx",
            line: 110,
            kind: "CompileError",
            reason: "Use of incompatible library",
          },
          {
            file: "src/components/DataTable.tsx",
            line: 200,
            kind: "CompileError",
            reason: "Use of incompatible library",
          },
          {
            file: "src/components/DataTable.tsx",
            line: 220,
            kind: "CompileError",
            reason: "Different reason",
          },
        ],
        sampleAllowlist,
      ),
    ).toEqual([
      "src/components/DataTable.tsx:200 [CompileError] Use of incompatible library",
      "src/components/DataTable.tsx:220 [CompileError] Different reason",
    ]);
  });

  it("has zero unexpected React Compiler bailouts across src/**/*.{ts,tsx}", async () => {
    const files = collectSourceFiles(SRC_DIR);
    expect(files.length).toBeGreaterThan(500);

    const { bailouts, compiledCount } = await scanFilesForBailouts(files);
    expect(compiledCount).toBeGreaterThan(400);

    expect(findUnexpectedBailouts(bailouts, ALLOWED_BAILOUTS)).toEqual([]);
    expect(ALLOWED_BAILOUTS).toHaveLength(0);
    expect(bailouts).toEqual([]);
  }, 120_000);

  it("caches per-file bailout results by content SHA-256 and invalidates on edits, version drift, corruption, or opt-out", async () => {
    const tmpDir = fs.mkdtempSync(path.join(os.tmpdir(), "og-bailout-cache-"));
    try {
      const cachePath = path.join(tmpDir, "cache", "bailouts.json");
      const okFile = path.join(tmpDir, "Good.tsx");
      const extraFile = path.join(tmpDir, "Extra.tsx");
      fs.writeFileSync(
        okFile,
        "export function Good({ x }: { x: number }) { return <div>{x}</div>; }\n",
      );
      fs.writeFileSync(extraFile, "export function Extra() { return <span />; }\n");

      const cold = await scanFilesForBailouts([okFile, extraFile], {
        baseDir: tmpDir,
        cachePath,
        versionKey: "v-test-1",
        disableCache: false,
      });
      expect(cold.cacheHits).toBe(0);
      expect(cold.compiledFiles).toBe(2);
      expect(cold.compiledCount).toBe(2);
      expect(cold.bailouts).toEqual([]);

      const warm = await scanFilesForBailouts([okFile, extraFile], {
        baseDir: tmpDir,
        cachePath,
        versionKey: "v-test-1",
        disableCache: false,
      });
      expect(warm.cacheHits).toBe(2);
      expect(warm.compiledFiles).toBe(0);
      expect(warm.compiledCount).toBe(2);

      fs.writeFileSync(
        okFile,
        `export function Good({ run }: { run: () => Promise<void> }) {
          const onClick = async () => {
            try { await run(); } finally { console.log("done"); }
          };
          return <button onClick={onClick}>Run</button>;
        }\n`,
      );
      const edited = await scanFilesForBailouts([okFile, extraFile], {
        baseDir: tmpDir,
        cachePath,
        versionKey: "v-test-1",
        disableCache: false,
      });
      expect(edited.cacheHits).toBe(1);
      expect(edited.compiledFiles).toBe(1);
      expect(edited.bailouts.length).toBeGreaterThan(0);

      const pruned = await scanFilesForBailouts([okFile], {
        baseDir: tmpDir,
        cachePath,
        versionKey: "v-test-1",
        disableCache: false,
      });
      expect(pruned.cacheHits).toBe(1);
      expect(pruned.compiledFiles).toBe(0);
      const stored = JSON.parse(fs.readFileSync(cachePath, "utf8")) as BailoutCachePayload;
      expect(Object.keys(stored.files)).toEqual(["Good.tsx"]);

      const versionDrift = await scanFilesForBailouts([okFile], {
        baseDir: tmpDir,
        cachePath,
        versionKey: "v-test-2",
        disableCache: false,
      });
      expect(versionDrift.cacheHits).toBe(0);
      expect(versionDrift.compiledFiles).toBe(1);

      fs.writeFileSync(cachePath, "{not-valid-json", "utf8");
      const corrupt = await scanFilesForBailouts([okFile], {
        baseDir: tmpDir,
        cachePath,
        versionKey: "v-test-2",
        disableCache: false,
      });
      expect(corrupt.cacheHits).toBe(0);
      expect(corrupt.compiledFiles).toBe(1);

      const disabled = await scanFilesForBailouts([okFile], {
        baseDir: tmpDir,
        cachePath,
        versionKey: "v-test-2",
        disableCache: true,
      });
      expect(disabled.cacheHits).toBe(0);
      expect(disabled.compiledFiles).toBe(1);

      const nullCache = await scanFilesForBailouts([okFile], {
        baseDir: tmpDir,
        cachePath: null,
        versionKey: "v-test-2",
        disableCache: false,
      });
      expect(nullCache.cacheHits).toBe(0);
      expect(nullCache.compiledFiles).toBe(1);

      const realKey = JSON.parse(computeCacheVersionKey(ADMIN_WEB_DIR)) as Record<string, unknown>;
      expect(realKey.schema).toBe(2);
      expect(typeof realKey.babel).toBe("string");
      expect(realKey.babel).not.toBe("unknown");
      expect(typeof realKey.babelParser).toBe("string");
      expect(realKey.babelParser).not.toBe("unknown");
      expect(typeof realKey.compiler).toBe("string");
      expect(realKey.compiler).not.toBe("unknown");
      expect(realKey.workerScriptSha256).toBe(
        createHash("sha256").update(WORKER_SCRIPT).digest("hex"),
      );

      const raceFile = path.join(tmpDir, "Race.tsx");
      const raceCachePath = path.join(tmpDir, "race-cache.json");
      const badSource = [
        'import { useRef } from "react";',
        "export function Race() {",
        "  const ref = useRef(0);",
        "  ref.current += 1;",
        "  return <div>{ref.current}</div>;",
        "}",
        "",
      ].join("\n");
      const goodSource = "export function Race() { return <div>ok</div>; }\n";
      fs.writeFileSync(raceFile, badSource, "utf8");
      const raceScan = await scanFilesForBailouts([raceFile], {
        baseDir: tmpDir,
        cachePath: raceCachePath,
        versionKey: "v-race",
        disableCache: false,
        deferWorkerRead: true,
        onBeforeWorkers: () => {
          fs.writeFileSync(raceFile, goodSource, "utf8");
        },
      });
      expect(raceScan.bailouts).toEqual([]);
      fs.writeFileSync(raceFile, badSource, "utf8");
      const restoredScan = await scanFilesForBailouts([raceFile], {
        baseDir: tmpDir,
        cachePath: raceCachePath,
        versionKey: "v-race",
        disableCache: false,
      });
      expect(restoredScan.cacheHits).toBe(0);
      expect(restoredScan.compiledFiles).toBe(1);
      expect(restoredScan.bailouts.length).toBeGreaterThan(0);
    } finally {
      fs.rmSync(tmpDir, { recursive: true, force: true });
    }
  }, 60_000);

  it("memoizes react-hook-form errors and isSubmitting directly in compiled SignupPage", () => {
    const adminReq = createRequire(path.join(ADMIN_WEB_DIR, "package.json"));
    const rolldownBabelEntry = adminReq.resolve("@rolldown/plugin-babel");
    const babelReq = createRequire(rolldownBabelEntry);
    const babelCore = babelReq("@babel/core") as {
      transformSync: (
        source: string,
        opts: Record<string, unknown>,
      ) => { code?: string | null } | null;
    };
    const reactCompiler = adminReq("babel-plugin-react-compiler") as unknown;
    const signupPath = path.join(SRC_DIR, "features/auth/components/SignupPage.tsx");
    const res = babelCore.transformSync(fs.readFileSync(signupPath, "utf8"), {
      filename: signupPath,
      babelrc: false,
      configFile: false,
      parserOpts: { plugins: ["typescript", "jsx"] },
      plugins: [reactCompiler],
    });
    const compiled = res?.code ?? "";
    expect(compiled).toMatch(/!==\s*errors\b/);
    expect(compiled).toMatch(/!==\s*isSubmitting\b/);
  });

  it("reads deferred i18n bundle state via useSyncExternalStore in compiled DashboardFeeds", () => {
    const adminReq = createRequire(path.join(ADMIN_WEB_DIR, "package.json"));
    const rolldownBabelEntry = adminReq.resolve("@rolldown/plugin-babel");
    const babelReq = createRequire(rolldownBabelEntry);
    const babelCore = babelReq("@babel/core") as {
      transformSync: (
        source: string,
        opts: Record<string, unknown>,
      ) => { code?: string | null } | null;
    };
    const reactCompiler = adminReq("babel-plugin-react-compiler") as unknown;
    const feedsPath = path.join(SRC_DIR, "features/dashboard/components/DashboardFeeds.tsx");
    const res = babelCore.transformSync(fs.readFileSync(feedsPath, "utf8"), {
      filename: feedsPath,
      babelrc: false,
      configFile: false,
      parserOpts: { plugins: ["typescript", "jsx"] },
      plugins: [reactCompiler],
    });
    const compiled = res?.code ?? "";
    expect(compiled).toMatch(/useSyncExternalStore\(/);
    expect(compiled).toMatch(/!==\s*bundleSnapshot\b/);
    expect(compiled).not.toMatch(/hasResourceBundle\([^)]*\);\s*\$\[/);
  });

  it("memoizes the reconstructed return object of useApiMutation on destructured mutation fields", () => {
    const adminReq = createRequire(path.join(ADMIN_WEB_DIR, "package.json"));
    const rolldownBabelEntry = adminReq.resolve("@rolldown/plugin-babel");
    const babelReq = createRequire(rolldownBabelEntry);
    const babelCore = babelReq("@babel/core") as {
      transformSync: (
        source: string,
        opts: Record<string, unknown>,
      ) => { code?: string | null } | null;
    };
    const reactCompiler = adminReq("babel-plugin-react-compiler") as unknown;
    const hookPath = path.join(SRC_DIR, "hooks/useApiMutation.ts");
    const res = babelCore.transformSync(fs.readFileSync(hookPath, "utf8"), {
      filename: hookPath,
      babelrc: false,
      configFile: false,
      parserOpts: { plugins: ["typescript", "jsx"] },
      plugins: [reactCompiler],
    });
    const compiled = res?.code ?? "";
    expect(compiled).toMatch(/!==\s*isPending\b/);
    expect(compiled).toMatch(/!==\s*mutate\b/);
    expect(compiled).toMatch(/!==\s*status\b/);
    expect(compiled).not.toMatch(/return\s+useMutation\(/);
  });
});
