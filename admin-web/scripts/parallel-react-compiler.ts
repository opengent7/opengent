import { createRequire } from "node:module";
import os from "node:os";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { Worker } from "node:worker_threads";

export interface ParallelReactCompilerRule {
  name: string;
  include: RegExp;
  exclude: RegExp;
  codeFilter: RegExp;
}

export interface ParallelReactCompilerOptions {
  adminDir?: string;
  sourceMap: boolean;
  workerCount?: number;
  rules: readonly ParallelReactCompilerRule[];
}

interface TransformRequest {
  id: number;
  code: string;
  filename: string;
  sourceMaps: boolean;
  parserPlugins: readonly string[];
}

interface TransformSuccessResponse {
  id: number;
  ok: true;
  code: string | null | undefined;
  map: unknown;
}

interface TransformErrorResponse {
  id: number;
  ok: false;
  message: string;
  loc?: { line: number; column: number };
  pos?: number;
  code?: string;
  reasonCode?: string;
}

type TransformResponse = TransformSuccessResponse | TransformErrorResponse;

interface QueuedJob {
  request: TransformRequest;
  resolve: (value: { code?: string; map?: unknown } | null) => void;
  reject: (err: Error & { loc?: unknown; pos?: number; pluginCode?: string }) => void;
}

interface WorkerSlot {
  worker: Worker;
  active: QueuedJob | null;
}

const DEFAULT_ADMIN_DIR = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..");

const WORKER_SCRIPT = `
const path = require("node:path");
const { createRequire } = require("node:module");
const { parentPort, workerData } = require("node:worker_threads");

const adminReq = createRequire(path.join(workerData.adminDir, "package.json"));
const rolldownBabelEntry = adminReq.resolve("@rolldown/plugin-babel");
const babelReq = createRequire(rolldownBabelEntry);
const babel = babelReq("@babel/core");
const reactCompilerPath = adminReq.resolve("babel-plugin-react-compiler");
const compilerPlugin = [reactCompilerPath, {}];

parentPort.on("message", (msg) => {
  try {
    const result = babel.transformSync(msg.code, {
      filename: msg.filename,
      babelrc: false,
      configFile: false,
      sourceMaps: msg.sourceMaps,
      inputSourceMap: false,
      parserOpts: {
        sourceType: "module",
        allowAwaitOutsideFunction: true,
        plugins: msg.parserPlugins,
      },
      plugins: [compilerPlugin],
    });
    parentPort.postMessage({
      id: msg.id,
      ok: true,
      code: result ? result.code : null,
      map: result ? result.map : null,
    });
  } catch (err) {
    parentPort.postMessage({
      id: msg.id,
      ok: false,
      message: err && err.message ? String(err.message) : String(err),
      loc: err && err.loc ? err.loc : undefined,
      pos: err && typeof err.pos === "number" ? err.pos : undefined,
      code: err && err.code ? String(err.code) : undefined,
      reasonCode: err && err.reasonCode ? String(err.reasonCode) : undefined,
    });
  }
});
`;

export function parserPluginsForId(id: string): readonly string[] {
  if (/\.tsx(?:$|\?)/.test(id)) return ["typescript", "jsx"];
  if (/\.jsx(?:$|\?)/.test(id)) return ["jsx"];
  if (/\.ts(?:$|\?)/.test(id)) return ["typescript"];
  return ["typescript", "jsx"];
}

export function resolveWorkerCount(explicit?: number): number {
  if (typeof explicit === "number" && Number.isInteger(explicit) && explicit >= 1) {
    return explicit;
  }
  const rawEnv = process.env.VITE_REACT_COMPILER_WORKERS;
  if (rawEnv) {
    const parsed = Number.parseInt(rawEnv, 10);
    if (Number.isInteger(parsed) && parsed >= 1) {
      return Math.min(parsed, 16);
    }
  }
  const parallelism =
    typeof os.availableParallelism === "function" ? os.availableParallelism() : os.cpus().length;
  return Math.max(1, Math.min(parallelism, 6));
}

export class ReactCompilerWorkerPool {
  private readonly adminDir: string;
  private readonly maxWorkers: number;
  private readonly slots = new Set<WorkerSlot>();
  private readonly idle: WorkerSlot[] = [];
  private readonly queue: QueuedJob[] = [];
  private nextId = 1;
  private closed = false;

  constructor(adminDir: string, maxWorkers: number) {
    this.adminDir = adminDir;
    this.maxWorkers = Math.max(1, maxWorkers);
  }

  transform(
    code: string,
    filename: string,
    sourceMaps: boolean,
  ): Promise<{ code?: string; map?: unknown } | null> {
    if (this.closed) {
      this.closed = false;
    }
    const request: TransformRequest = {
      id: this.nextId++,
      code,
      filename,
      sourceMaps,
      parserPlugins: parserPluginsForId(filename),
    };
    return new Promise((resolve, reject) => {
      const job: QueuedJob = { request, resolve, reject };
      const slot = this.acquireWorker();
      if (slot) {
        this.dispatch(slot, job);
      } else {
        this.queue.push(job);
      }
    });
  }

  async close(): Promise<void> {
    this.closed = true;
    while (this.queue.length > 0) {
      const job = this.queue.shift()!;
      job.reject(new Error("React Compiler worker pool closed before job completed"));
    }
    const toTerminate = Array.from(this.slots);
    this.slots.clear();
    this.idle.length = 0;
    await Promise.allSettled(
      toTerminate.map((slot) => {
        if (slot.active) {
          slot.active.reject(new Error("React Compiler worker pool closed during transform"));
          slot.active = null;
        }
        return slot.worker.terminate();
      }),
    );
  }

  private acquireWorker(): WorkerSlot | null {
    const existing = this.idle.pop();
    if (existing) return existing;
    if (this.slots.size >= this.maxWorkers) return null;

    const worker = new Worker(WORKER_SCRIPT, {
      eval: true,
      workerData: { adminDir: this.adminDir },
    });
    const slot: WorkerSlot = { worker, active: null };
    this.slots.add(slot);

    worker.on("message", (msg: TransformResponse) => {
      const job = slot.active;
      slot.active = null;
      if (job) {
        if (msg.ok) {
          job.resolve(msg.code != null ? { code: msg.code, map: msg.map ?? undefined } : null);
        } else {
          const err = new Error(`[BabelError] ${msg.message}`) as Error & {
            loc?: unknown;
            pos?: number;
            pluginCode?: string;
          };
          if (msg.loc) err.loc = msg.loc;
          if (typeof msg.pos === "number") err.pos = msg.pos;
          if (msg.code || msg.reasonCode) {
            err.pluginCode = `${msg.code ?? ""}:${msg.reasonCode ?? ""}`;
          }
          job.reject(err);
        }
      }
      if (this.closed || !this.slots.has(slot)) return;
      const next = this.queue.shift();
      if (next) {
        this.dispatch(slot, next);
      } else {
        this.idle.push(slot);
      }
    });

    const handleFailure = (err: Error) => {
      this.slots.delete(slot);
      const idx = this.idle.indexOf(slot);
      if (idx !== -1) this.idle.splice(idx, 1);
      const job = slot.active;
      slot.active = null;
      if (job) job.reject(err);
      if (!this.closed && this.queue.length > 0) {
        const replacement = this.acquireWorker();
        if (replacement) {
          const next = this.queue.shift()!;
          this.dispatch(replacement, next);
        }
      }
    };

    worker.on("error", handleFailure);
    worker.on("exit", (exitCode) => {
      if (!this.closed && this.slots.has(slot)) {
        handleFailure(new Error(`React Compiler worker exited unexpectedly (code ${exitCode})`));
      }
    });

    return slot;
  }

  private dispatch(slot: WorkerSlot, job: QueuedJob): void {
    slot.active = job;
    slot.worker.postMessage(job.request);
  }
}

export function parallelReactCompilerPlugins(options: ParallelReactCompilerOptions) {
  const adminDir = options.adminDir ?? DEFAULT_ADMIN_DIR;
  const maxWorkers = resolveWorkerCount(options.workerCount);
  const pool = new ReactCompilerWorkerPool(adminDir, maxWorkers);
  const totalRules = options.rules.length;
  let endedCount = 0;

  // external: Verify babel-plugin-react-compiler is resolvable up front before Rolldown begins transforming.
  const adminReq = createRequire(path.join(adminDir, "package.json"));
  adminReq.resolve("babel-plugin-react-compiler");

  return options.rules.map((rule) => ({
    name: rule.name,
    apply: "build" as const,
    enforce: "pre" as const,
    applyToEnvironment(environment: { config?: { consumer?: string } }) {
      return environment?.config?.consumer === "client";
    },
    buildStart() {
      endedCount = 0;
    },
    transform: {
      filter: {
        id: {
          include: [rule.include],
          exclude: [rule.exclude],
        },
        code: [rule.codeFilter],
      },
      async handler(this: { error: (err: unknown) => never }, code: string, id: string) {
        try {
          const result = await pool.transform(code, id, options.sourceMap);
          return result ?? undefined;
        } catch (err) {
          const babelErr = err as Error & {
            loc?: unknown;
            pos?: number;
            pluginCode?: string;
          };
          this.error({
            message: babelErr.message,
            loc: babelErr.loc,
            pos: babelErr.pos,
            cause: babelErr,
            pluginCode: babelErr.pluginCode,
          });
        }
      },
    },
    async buildEnd(err?: Error) {
      endedCount += 1;
      if (err || endedCount >= totalRules) {
        await pool.close();
      }
    },
    async closeBundle() {
      await pool.close();
    },
  }));
}
