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

const ALLOWED_BAILOUTS: ReadonlySet<string> = new Set([
  // external: TanStack Table v8 useReactTable() is flagged incompatible by React Compiler.
  "src/components/DataTable.tsx",
  // external: Owned by parallel PR-A / PR-C branches and excluded here to avoid merge conflicts.
  "src/features/instances/components/InstanceSnapshotsCard.tsx",
  "src/features/instances/components/InstancesTable.tsx",
]);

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

  const results = await Promise.all(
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
          let settled = false;
          worker.on("message", (msg: WorkerResult) => {
            settled = true;
            resolve(msg);
          });
          worker.on("error", (err) => {
            if (!settled) {
              settled = true;
              reject(err);
            }
          });
          worker.on("exit", (code) => {
            if (!settled && code !== 0) {
              reject(new Error(`React Compiler worker exited with code ${code}`));
            }
          });
        }),
    ),
  );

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
  it("detects inline try...finally bailouts in components (detector sanity check)", () => {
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
  });

  it("has zero unexpected React Compiler bailouts across src/**/*.{ts,tsx}", async () => {
    const files = collectSourceFiles(SRC_DIR);
    expect(files.length).toBeGreaterThan(500);

    const { bailouts, compiledCount } = await scanFilesForBailouts(files);
    expect(compiledCount).toBeGreaterThan(400);

    const unexpected = bailouts.filter((b) => !ALLOWED_BAILOUTS.has(b.file));
    expect(unexpected.map((b) => `${b.file}:${b.line} [${b.kind}] ${b.reason}`)).toEqual([]);
  }, 60_000);
});
