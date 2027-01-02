import { createHash } from "node:crypto";
import fs from "node:fs";
import { createRequire } from "node:module";
import os from "node:os";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { Worker, type WorkerOptions } from "node:worker_threads";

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
  cacheDir?: string | null;
  rules: readonly ParallelReactCompilerRule[];
}

export interface ReactCompilerWorkerLike {
  on(event: "message", listener: (msg: TransformResponse) => void): this;
  on(event: "error", listener: (err: Error) => void): this;
  on(event: "exit", listener: (exitCode: number) => void): this;
  postMessage(value: unknown): void;
  terminate(): Promise<number>;
}

export type ReactCompilerWorkerFactory = (
  script: string,
  options: WorkerOptions,
) => ReactCompilerWorkerLike;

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
  worker: ReactCompilerWorkerLike;
  active: QueuedJob | null;
}

const DEFAULT_ADMIN_DIR = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..");
const MAX_WORKER_COUNT = 16;
const CACHE_SCHEMA_VERSION = 1;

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
  const pathname = id.split(/[?#]/, 1)[0] ?? "";
  if (/\.[jt]sx$/i.test(pathname)) return ["typescript", "jsx"];
  if (/\.[cm]?[jt]s$/i.test(pathname)) return ["typescript"];
  return ["typescript", "jsx"];
}

export function resolveWorkerCount(explicit?: number): number {
  if (typeof explicit === "number" && Number.isInteger(explicit) && explicit >= 1) {
    return Math.min(explicit, MAX_WORKER_COUNT);
  }
  const rawEnv = process.env.VITE_REACT_COMPILER_WORKERS?.trim();
  if (rawEnv) {
    const parsed = Number(rawEnv);
    if (Number.isInteger(parsed) && parsed >= 1) {
      return Math.min(parsed, MAX_WORKER_COUNT);
    }
  }
  const parallelism =
    typeof os.availableParallelism === "function" ? os.availableParallelism() : os.cpus().length;
  return Math.max(1, Math.min(parallelism, 6));
}

export function resolveCacheDir(adminDir: string, explicit?: string | null): string | null {
  if (explicit === null) return null;
  if (typeof explicit === "string") {
    const trimmed = explicit.trim();
    return trimmed ? trimmed : null;
  }
  const enabled = process.env.VITE_REACT_COMPILER_CACHE?.trim();
  if (enabled === "0" || enabled === "false") return null;
  const envDir = process.env.VITE_REACT_COMPILER_CACHE_DIR?.trim();
  if (envDir) return envDir;
  return path.join(adminDir, "node_modules", ".cache", "react-compiler");
}

const WORKER_SCRIPT_HASH = createHash("sha256").update(WORKER_SCRIPT).digest("hex").slice(0, 16);

export function resolveCompilerFingerprint(adminDir: string): string | null {
  try {
    const adminReq = createRequire(path.join(adminDir, "package.json"));
    const compilerPkg = adminReq("babel-plugin-react-compiler/package.json") as {
      version?: string;
    };
    const rolldownBabelEntry = adminReq.resolve("@rolldown/plugin-babel");
    const babelReq = createRequire(rolldownBabelEntry);
    const babelPkg = babelReq("@babel/core/package.json") as { version?: string };
    if (!compilerPkg.version || !babelPkg.version) {
      return null;
    }
    const babelCoreEntry = babelReq.resolve("@babel/core");
    const babelCoreReq = createRequire(babelCoreEntry);
    const parserPkg = babelCoreReq("@babel/parser/package.json") as { version?: string };
    const generatorPkg = babelCoreReq("@babel/generator/package.json") as { version?: string };
    if (!parserPkg.version || !generatorPkg.version) {
      return null;
    }
    return `v${CACHE_SCHEMA_VERSION}:rc=${compilerPkg.version}:babel=${babelPkg.version}:parser=${parserPkg.version}:gen=${generatorPkg.version}:worker=${WORKER_SCRIPT_HASH}`;
  } catch {
    return null;
  }
}

export function normalizeCacheFilename(
  adminDir: string,
  filename: string,
  sourceMaps: boolean,
): string {
  if (sourceMaps || adminDir.includes("node_modules") || filename.includes("node_modules")) {
    return filename;
  }
  const rel = path.relative(adminDir, filename).split(path.sep).join("/");
  return rel.startsWith("..") ? filename : rel;
}

function readDiskCacheEntry(
  cacheFile: string,
): { hit: true; value: { code?: string; map?: unknown } | null } | { hit: false } {
  try {
    const raw = fs.readFileSync(cacheFile, "utf8");
    const parsed = JSON.parse(raw) as { v?: number; code?: unknown; map?: unknown };
    if (parsed?.v !== CACHE_SCHEMA_VERSION) return { hit: false };
    if (parsed.code === null) return { hit: true, value: null };
    if (typeof parsed.code !== "string") return { hit: false };
    return {
      hit: true,
      value: { code: parsed.code, map: parsed.map === null ? undefined : parsed.map },
    };
  } catch {
    return { hit: false };
  }
}

function writeDiskCacheEntry(
  cacheFile: string,
  value: { code?: string; map?: unknown } | null,
): void {
  const dir = path.dirname(cacheFile);
  const tmp = `${cacheFile}.${process.pid}.${Math.random().toString(16).slice(2)}.tmp`;
  let renamed = false;
  try {
    fs.mkdirSync(dir, { recursive: true });
    const payload = JSON.stringify({
      v: CACHE_SCHEMA_VERSION,
      code: value?.code ?? null,
      map: value?.map ?? null,
    });
    fs.writeFileSync(tmp, payload, "utf8");
    fs.renameSync(tmp, cacheFile);
    renamed = true;
  } catch {
    return;
  } finally {
    if (!renamed) {
      try {
        fs.unlinkSync(tmp);
      } catch {
        // external: Ignore best-effort temp cleanup failure when disk write/rename already failed.
      }
    }
  }
}

function toError(err: unknown): Error {
  return err instanceof Error ? err : new Error(String(err));
}

export class ReactCompilerWorkerPool {
  private readonly adminDir: string;
  private readonly maxWorkers: number;
  private readonly workerFactory: ReactCompilerWorkerFactory;
  private readonly cacheDir: string | null;
  private readonly cacheFingerprint: string;
  private readonly slots = new Set<WorkerSlot>();
  private readonly idle: WorkerSlot[] = [];
  private readonly queue: QueuedJob[] = [];
  private nextId = 1;
  private closed = false;

  constructor(
    adminDir: string,
    maxWorkers: number,
    workerFactory: ReactCompilerWorkerFactory = (script, options) => new Worker(script, options),
    options?: { cacheDir?: string | null; fingerprintOverride?: string | null },
  ) {
    this.adminDir = adminDir;
    this.maxWorkers = Math.max(1, Math.min(Math.trunc(maxWorkers) || 1, MAX_WORKER_COUNT));
    this.workerFactory = workerFactory;
    const requestedCacheDir = options?.cacheDir ?? null;
    const fingerprint = requestedCacheDir
      ? options?.fingerprintOverride !== undefined
        ? options.fingerprintOverride
        : resolveCompilerFingerprint(adminDir)
      : null;
    if (requestedCacheDir && fingerprint) {
      this.cacheDir = requestedCacheDir;
      this.cacheFingerprint = fingerprint;
    } else {
      this.cacheDir = null;
      this.cacheFingerprint = "";
    }
  }

  get activeWorkerCount(): number {
    return this.slots.size;
  }

  get queuedCount(): number {
    return this.queue.length;
  }

  get isDiskCacheEnabled(): boolean {
    return this.cacheDir !== null;
  }

  private cacheFileFor(
    code: string,
    filename: string,
    sourceMaps: boolean,
    parserPlugins: readonly string[],
  ): string | null {
    if (!this.cacheDir) return null;
    const keyInput = JSON.stringify([
      this.cacheFingerprint,
      sourceMaps,
      parserPlugins,
      filename.includes("node_modules"),
      normalizeCacheFilename(this.adminDir, filename, sourceMaps),
      code,
    ]);
    const digest = createHash("sha256").update(keyInput).digest("hex");
    return path.join(this.cacheDir, digest.slice(0, 2), `${digest}.json`);
  }

  transform(
    code: string,
    filename: string,
    sourceMaps: boolean,
  ): Promise<{ code?: string; map?: unknown } | null> {
    if (this.closed) {
      this.closed = false;
    }
    const parserPlugins = parserPluginsForId(filename);
    const cacheFile = this.cacheFileFor(code, filename, sourceMaps, parserPlugins);
    if (cacheFile) {
      const cached = readDiskCacheEntry(cacheFile);
      if (cached.hit) {
        return Promise.resolve(cached.value);
      }
    }
    const request: TransformRequest = {
      id: this.nextId++,
      code,
      filename,
      sourceMaps,
      parserPlugins,
    };
    return new Promise((resolve, reject) => {
      const wrappedResolve = (value: { code?: string; map?: unknown } | null) => {
        if (cacheFile) {
          writeDiskCacheEntry(cacheFile, value);
        }
        resolve(value);
      };
      const job: QueuedJob = { request, resolve: wrappedResolve, reject };
      let slot: WorkerSlot | null;
      try {
        slot = this.acquireWorker();
      } catch (err) {
        reject(toError(err));
        return;
      }
      if (slot) {
        this.dispatch(slot, job);
      } else {
        this.queue.push(job);
      }
    });
  }

  async close(): Promise<void> {
    this.closed = true;
    this.rejectQueuedJobs(new Error("React Compiler worker pool closed before job completed"));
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

  private rejectQueuedJobs(err: Error): void {
    while (this.queue.length > 0) {
      const job = this.queue.shift()!;
      job.reject(err);
    }
  }

  private removeSlot(slot: WorkerSlot): void {
    this.slots.delete(slot);
    const idx = this.idle.indexOf(slot);
    if (idx !== -1) this.idle.splice(idx, 1);
  }

  private pumpQueue(): void {
    while (!this.closed && this.queue.length > 0) {
      let replacement: WorkerSlot | null;
      try {
        replacement = this.acquireWorker();
      } catch (err) {
        this.rejectQueuedJobs(toError(err));
        return;
      }
      if (!replacement) return;
      const next = this.queue.shift()!;
      this.dispatch(replacement, next);
    }
  }

  private handleSlotFailure(slot: WorkerSlot, err: Error): void {
    this.removeSlot(slot);
    const job = slot.active;
    slot.active = null;
    if (job) job.reject(err);
    this.pumpQueue();
  }

  private acquireWorker(): WorkerSlot | null {
    const existing = this.idle.pop();
    if (existing) return existing;
    if (this.slots.size >= this.maxWorkers) return null;

    const worker = this.workerFactory(WORKER_SCRIPT, {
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

    worker.on("error", (err) => {
      if (this.slots.has(slot)) {
        this.handleSlotFailure(slot, toError(err));
      }
    });
    worker.on("exit", (exitCode) => {
      if (!this.closed && this.slots.has(slot)) {
        this.handleSlotFailure(
          slot,
          new Error(`React Compiler worker exited unexpectedly (code ${exitCode})`),
        );
      }
    });

    return slot;
  }

  private dispatch(slot: WorkerSlot, job: QueuedJob): void {
    slot.active = job;
    try {
      slot.worker.postMessage(job.request);
    } catch (err) {
      const dispatchErr = toError(err);
      this.removeSlot(slot);
      slot.active = null;
      void Promise.resolve(slot.worker.terminate()).catch(() => undefined);
      job.reject(dispatchErr);
      this.pumpQueue();
    }
  }
}

export function parallelReactCompilerPlugins(options: ParallelReactCompilerOptions) {
  const adminDir = options.adminDir ?? DEFAULT_ADMIN_DIR;
  const maxWorkers = resolveWorkerCount(options.workerCount);
  const cacheDir = resolveCacheDir(adminDir, options.cacheDir);
  const pool = new ReactCompilerWorkerPool(adminDir, maxWorkers, undefined, { cacheDir });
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
