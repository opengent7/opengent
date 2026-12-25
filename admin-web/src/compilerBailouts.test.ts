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

type WorkerResult = {
  bailouts: BailoutRecord[];
  compiledCount: number;
};

const ADMIN_WEB_DIR = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..");
const SRC_DIR = path.join(ADMIN_WEB_DIR, "src");

type AllowlistEntry = {
  file: string;
  kind: string;
  reason: string;
  count: number;
};

const ALLOWED_BAILOUTS: readonly AllowlistEntry[] = [
  // external: TanStack Table v8 useReactTable() is flagged incompatible by React Compiler.
  {
    file: "src/components/DataTable.tsx",
    kind: "CompileError",
    reason: "Use of incompatible library",
    count: 1,
  },
  // external: Owned by parallel PR-A scope and excluded here to avoid merge conflicts.
  {
    file: "src/features/instances/components/InstanceSnapshotsCard.tsx",
    kind: "CompileError",
    reason: "(BuildHIR::lowerStatement) Handle TryStatement with a finalizer ('finally') clause",
    count: 1,
  },
];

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
const fs = require("node:fs");
const path = require("node:path");
const { createRequire } = require("node:module");
const { parentPort, workerData } = require("node:worker_threads");

const { adminDir, files, skipPattern } = workerData;
const reactTsRe = new RegExp(skipPattern);
const adminReq = createRequire(path.join(adminDir, "package.json"));
const rolldownBabelEntry = adminReq.resolve("@rolldown/plugin-babel");
const babelReq = createRequire(rolldownBabelEntry);
const { transformSync } = babelReq("@babel/core");
const reactCompiler = adminReq("babel-plugin-react-compiler");

const bailouts = [];
let compiledCount = 0;

for (const file of files) {
  const code = fs.readFileSync(file, "utf8");
  if (file.endsWith(".ts") && !reactTsRe.test(code)) continue;
  const rel = path.relative(adminDir, file).split(path.sep).join("/");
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
                compiledCount += 1;
              } else if (event.kind === "CompileError" || event.kind === "CompileSkip") {
                const loc = event.detail?.loc?.start ?? event.fnLoc?.start;
                bailouts.push({
                  file: rel,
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
}

parentPort.postMessage({ bailouts, compiledCount });
`;

async function scanFilesForBailouts(files: readonly string[]): Promise<WorkerResult> {
  const workerCount = Math.max(1, Math.min(os.availableParallelism(), 8, files.length));
  const buckets: string[][] = Array.from({ length: workerCount }, () => []);
  for (let i = 0; i < files.length; i++) {
    buckets[i % workerCount]!.push(files[i]!);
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
                adminDir: ADMIN_WEB_DIR,
                files: bucket,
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

  const bailouts: BailoutRecord[] = [];
  let compiledCount = 0;
  for (const r of results) {
    bailouts.push(...r.bailouts);
    compiledCount += r.compiledCount;
  }
  bailouts.sort((a, b) => a.file.localeCompare(b.file) || a.line - b.line);
  return { bailouts, compiledCount };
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
  }, 120_000);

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
});
