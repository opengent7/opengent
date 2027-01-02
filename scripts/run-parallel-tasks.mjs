#!/usr/bin/env node

import { spawn } from "node:child_process";
import { accessSync, constants as fsConstants, copyFileSync, existsSync, mkdirSync, readdirSync, statSync } from "node:fs";
import { availableParallelism } from "node:os";
import path from "node:path";
import { fileURLToPath } from "node:url";

const scriptDir = path.dirname(fileURLToPath(import.meta.url));
const defaultRepoRoot = path.resolve(scriptDir, "..");

export function signalExitCode(signal) {
  if (signal === "SIGINT") return 130;
  if (signal === "SIGTERM") return 143;
  if (signal === "SIGHUP") return 129;
  return 1;
}

export function splitCommandString(raw) {
  const parts = [];
  let cur = "";
  let quote = null;
  let escaped = false;
  let hasToken = false;

  for (let i = 0; i < raw.length; i++) {
    const ch = raw[i];
    if (escaped) {
      if (ch !== "\n") {
        cur += ch;
      }
      escaped = false;
      continue;
    }
    if (quote === "'") {
      if (ch === "'") {
        quote = null;
      } else {
        cur += ch;
      }
      continue;
    }
    if (quote === '"') {
      if (ch === '"') {
        quote = null;
      } else if (ch === "\\") {
        if (i + 1 >= raw.length) {
          throw new Error(`unterminated escape in command: ${raw}`);
        }
        const next = raw[i + 1];
        if (next === '"' || next === "\\" || next === "$" || next === "`") {
          cur += next;
          i += 1;
        } else if (next === "\n") {
          i += 1;
        } else {
          cur += "\\";
        }
      } else {
        cur += ch;
      }
      continue;
    }
    if (ch === "\\") {
      escaped = true;
      hasToken = true;
    } else if (ch === "'" || ch === '"') {
      quote = ch;
      hasToken = true;
    } else if (/\s/.test(ch)) {
      if (hasToken) {
        parts.push(cur);
        cur = "";
        hasToken = false;
      }
    } else {
      cur += ch;
      hasToken = true;
    }
  }
  if (escaped || quote !== null) {
    throw new Error(`unterminated quote or escape in command: ${raw}`);
  }
  if (hasToken) parts.push(cur);
  if (parts.length === 0 || parts[0] === "") {
    throw new Error("empty command string");
  }
  return { cmd: parts[0], args: parts.slice(1) };
}

const NOT_FOUND_OR_NONEXEC_CODES = new Set(["ENOENT", "ENOTDIR", "EACCES", "EPERM", "ELOOP", "ENAMETOOLONG"]);

function isExecutableFilePath(candidate) {
  let st;
  try {
    st = statSync(candidate);
  } catch (err) {
    if (err && NOT_FOUND_OR_NONEXEC_CODES.has(err.code)) return false;
    throw err;
  }
  if (!st.isFile()) return false;
  if (process.platform === "win32") return true;
  try {
    accessSync(candidate, fsConstants.X_OK);
    return true;
  } catch (err) {
    if (err && NOT_FOUND_OR_NONEXEC_CODES.has(err.code)) return false;
    throw err;
  }
}

export function commandExists(name, env = process.env) {
  if (typeof name !== "string" || name.length === 0) {
    return false;
  }
  const hasSep = name.includes("/") || (process.platform === "win32" && name.includes("\\"));
  const exts =
    process.platform === "win32"
      ? (env?.PATHEXT || ".COM;.EXE;.BAT;.CMD").split(";").filter(Boolean)
      : [""];

  const checkWithExts = (base) => {
    if (process.platform === "win32") {
      if (isExecutableFilePath(base)) return true;
      for (const ext of exts) {
        if (isExecutableFilePath(`${base}${ext}`)) return true;
      }
      return false;
    }
    return isExecutableFilePath(base);
  };

  if (hasSep) {
    return checkWithExts(name);
  }
  const rawPath = env && typeof env.PATH === "string" ? env.PATH : "";
  if (!rawPath) return false;
  for (const dir of rawPath.split(path.delimiter)) {
    if (!dir) continue;
    if (checkWithExts(path.join(dir, name))) return true;
  }
  return false;
}

export function resolveConcurrency(env = process.env) {
  if (env.SERIAL === "1") return 1;
  if (env.JOBS !== undefined && env.JOBS !== "") {
    const parsed = Number(env.JOBS);
    if (!Number.isSafeInteger(parsed) || parsed < 1) {
      throw new RangeError(`JOBS must be a positive integer, got ${env.JOBS}`);
    }
    return parsed;
  }
  return Math.max(2, Math.min(6, availableParallelism()));
}

function copyCrdFiles(repoRoot) {
  const srcDir = path.join(repoRoot, "server/internal/provider/k8s/crd");
  const dstDir = path.join(repoRoot, "deploy/helm/opengent-operator/crds");
  mkdirSync(dstDir, { recursive: true });
  const yamlFiles = readdirSync(srcDir)
    .filter((name) => name.endsWith(".yaml"))
    .sort();
  if (yamlFiles.length === 0) {
    throw new Error(`no CRD .yaml files found in ${srcDir}`);
  }
  for (const name of yamlFiles) {
    copyFileSync(path.join(srcDir, name), path.join(dstDir, name));
  }
}

export function buildGenTasks(repoRoot, env = process.env, { hasCommand = commandExists } = {}) {
  const serverDir = path.join(repoRoot, "server");
  const protoDir = path.join(serverDir, "proto");
  const oapiCodegen = splitCommandString(env.OAPI_CODEGEN || "go tool oapi-codegen");
  const sqlc = splitCommandString(env.SQLC || "go tool sqlc");
  const buf = splitCommandString(env.BUF || "go tool buf");
  const controllerGen = splitCommandString(env.CONTROLLER_GEN || "go tool controller-gen");

  const tasks = [
    {
      id: "openapi-server",
      steps: [
        {
          cmd: "go",
          args: ["run", "./internal/tools/specrewrite", "api/openapi.yaml", ".build/openapi.server.yaml"],
          cwd: serverDir,
        },
        {
          cmd: oapiCodegen.cmd,
          args: [...oapiCodegen.args, "-config", "api/oapi-codegen.yaml", ".build/openapi.server.yaml"],
          cwd: serverDir,
        },
      ],
    },
    {
      id: "http-operations",
      steps: [
        {
          cmd: "go",
          args: ["run", "./internal/tools/httpopsgen", "api/openapi.yaml", "internal/http/operations_gen.go"],
          cwd: serverDir,
        },
      ],
    },
    {
      id: "ogctl-catalog",
      dependsOn: ["openapi-server"],
      steps: [
        {
          cmd: "go",
          args: ["test", "./cmd/ogctl", "-run", "^TestOpsCatalogGen$", "-update"],
          cwd: serverDir,
        },
      ],
    },
    {
      id: "openapi-sdk-go",
      steps: [
        {
          cmd: oapiCodegen.cmd,
          args: [...oapiCodegen.args, "-config", "../sdk/go/oapi-codegen.yaml", "api/openapi.yaml"],
          cwd: serverDir,
        },
        {
          cmd: "go",
          args: ["run", "./internal/tools/gensdk", "api/openapi.yaml", "../sdk/go"],
          cwd: serverDir,
        },
      ],
    },
    {
      id: "sqlc",
      steps: [{ cmd: sqlc.cmd, args: [...sqlc.args, "generate"], cwd: serverDir }],
    },
    {
      id: "proto",
      steps: [
        { cmd: buf.cmd, args: [...buf.args, "lint"], cwd: protoDir },
        { cmd: buf.cmd, args: [...buf.args, "generate"], cwd: protoDir },
      ],
    },
    {
      id: "mgdigest",
      dependsOn: ["sqlc", "proto"],
      steps: [
        {
          cmd: "go",
          args: ["run", "./internal/tools/mgdigest", "internal/modelgateway/catalog/digests_gen.go"],
          cwd: serverDir,
        },
      ],
    },
    {
      id: "modelmetagen",
      steps: [
        {
          cmd: "go",
          args: [
            "run",
            "./internal/tools/modelmetagen",
            "internal/modelgateway/modelmeta/bundled/api.json.gz",
            "internal/modelgateway/modelmeta/bundled/catalog.bin.gz",
          ],
          cwd: serverDir,
        },
      ],
    },
    {
      id: "config-reference",
      steps: [
        {
          cmd: "go",
          args: ["test", "./internal/config", "-run", "^TestReference$", "-update"],
          cwd: serverDir,
        },
      ],
    },
    {
      id: "k8s-crd",
      steps: [
        {
          cmd: controllerGen.cmd,
          args: [
            ...controllerGen.args,
            "object",
            "paths=./internal/provider/k8s/api/...",
            "crd",
            "paths=./internal/provider/k8s/api/...",
            "output:crd:dir=./internal/provider/k8s/crd",
          ],
          cwd: serverDir,
        },
        {
          fn: () => copyCrdFiles(repoRoot),
          display: "cp server/internal/provider/k8s/crd/*.yaml deploy/helm/opengent-operator/crds/",
        },
      ],
    },
  ];

  const skippedMessages = [];
  if (hasCommand("pnpm", env)) {
    tasks.push({
      id: "sdk-typescript",
      steps: [{ cmd: "pnpm", args: ["-C", "sdk/typescript", "gen"], cwd: repoRoot }],
    });
  } else {
    skippedMessages.push("pnpm 不可用，跳过 TypeScript SDK 生成");
  }

  if (hasCommand("uv", env)) {
    tasks.push({
      id: "sdk-python",
      steps: [
        {
          cmd: "uv",
          args: ["run", "--frozen", "python", "scripts/generate.py"],
          cwd: path.join(repoRoot, "sdk/python"),
        },
      ],
    });
  } else {
    skippedMessages.push("uv 不可用，跳过 Python SDK 生成");
  }

  return { tasks, skippedMessages };
}

export function buildLintTasks(
  repoRoot,
  env = process.env,
  { hasCommand = commandExists, pathExists = existsSync, listDir = readdirSync } = {},
) {
  const serverDir = path.join(repoRoot, "server");
  const factoryctl = splitCommandString(env.FACTORYCTL || "go run ./internal/tools/factoryctl");
  const hasPnpm = hasCommand("pnpm", env);
  const hasActionlint = hasCommand("actionlint", env);

  const tasks = [
    {
      id: "go-golangci-lint",
      steps: [{ cmd: "go", args: ["tool", "golangci-lint", "run", "./..."], cwd: serverDir }],
    },
    {
      id: "go-commentlint",
      steps: [{ cmd: "go", args: ["run", "./internal/tools/commentlint", ".", "../sdk/go"], cwd: serverDir }],
    },
  ];

  const skippedMessages = [];
  if (hasPnpm) {
    tasks.push(
      {
        id: "admin-web-typecheck",
        steps: [{ cmd: "pnpm", args: ["-C", "admin-web", "typecheck"], cwd: repoRoot }],
      },
      {
        id: "admin-web-lint",
        steps: [{ cmd: "pnpm", args: ["-C", "admin-web", "lint"], cwd: repoRoot }],
      },
      {
        id: "admin-web-fmt",
        steps: [{ cmd: "pnpm", args: ["-C", "admin-web", "fmt:check"], cwd: repoRoot }],
      },
    );
  } else {
    skippedMessages.push("pnpm 不可用，跳过 admin-web");
  }

  const hasTsCompiler = pathExists(path.join(repoRoot, "admin-web/node_modules/typescript"));
  // admin-web lint already runs scripts/check-comments.mjs on admin-web; avoid scanning it twice when pnpm is available.
  const commentTargets = hasTsCompiler
    ? hasPnpm
      ? ["sdk/typescript", "sdk/python"]
      : ["admin-web", "sdk/typescript", "sdk/python"]
    : ["sdk/python"];

  const factoryCheckArgs = [...factoryctl.args, "check", "--repo", ".."];
  if (Object.hasOwn(env, "FACTORY_ARGS")) {
    factoryCheckArgs.push("--args-from-env", "FACTORY_ARGS");
  }

  tasks.push(
    {
      id: "check-comments",
      steps: [{ cmd: process.execPath, args: ["scripts/check-comments.mjs", ...commentTargets], cwd: repoRoot }],
    },
    {
      id: "check-doc-links",
      steps: [{ cmd: process.execPath, args: ["scripts/check-doc-links.mjs"], cwd: repoRoot }],
    },
    {
      id: "factory-check",
      steps: [{ cmd: factoryctl.cmd, args: factoryCheckArgs, cwd: serverDir }],
    },
  );

  if (hasActionlint) {
    const workflowsDir = path.join(repoRoot, ".github/workflows");
    const workflowFiles = pathExists(workflowsDir)
      ? listDir(workflowsDir)
          .filter((name) => name.endsWith(".yml"))
          .sort()
          .map((name) => path.join(".github/workflows", name))
      : [];
    if (workflowFiles.length > 0) {
      tasks.push({
        id: "actionlint",
        steps: [{ cmd: "actionlint", args: workflowFiles, cwd: repoRoot }],
      });
    }
  }

  return { tasks, skippedMessages };
}

export function buildTestTasks(repoRoot, env = process.env, { hasCommand = commandExists } = {}) {
  const serverDir = path.join(repoRoot, "server");
  const sdkGoDir = path.join(repoRoot, "sdk/go");
  const sdkPyDir = path.join(repoRoot, "sdk/python");

  const tasks = [
    {
      id: "server-go-test",
      steps: [{ cmd: "go", args: ["test", "./..."], cwd: serverDir }],
    },
    {
      id: "sdk-go-test",
      steps: [{ cmd: "go", args: ["test", "./..."], cwd: sdkGoDir }],
    },
  ];

  const skippedMessages = [];
  if (hasCommand("uv", env)) {
    tasks.push({
      id: "sdk-python-test",
      steps: [{ cmd: "uv", args: ["run", "--frozen", "pytest", "-q"], cwd: sdkPyDir }],
    });
  } else {
    skippedMessages.push("uv 不可用，跳过 sdk/python");
  }

  if (hasCommand("pnpm", env)) {
    tasks.push(
      {
        id: "admin-web-test",
        steps: [{ cmd: "pnpm", args: ["-C", "admin-web", "test"], cwd: repoRoot }],
      },
      {
        id: "dependency-security",
        steps: [{ cmd: "pnpm", args: ["test:dependency-security"], cwd: repoRoot }],
      },
    );
  } else {
    skippedMessages.push("pnpm 不可用，跳过 admin-web");
  }

  return { tasks, skippedMessages };
}

export function buildTestRaceTasks(repoRoot, env = process.env) {
  const serverDir = path.join(repoRoot, "server");
  const sdkGoDir = path.join(repoRoot, "sdk/go");
  const timeout = env.TEST_RACE_TIMEOUT || "25m";

  return {
    tasks: [
      {
        id: "server-go-test-race",
        steps: [{ cmd: "go", args: ["test", "-race", "-timeout", timeout, "./..."], cwd: serverDir }],
      },
      {
        id: "sdk-go-test-race",
        steps: [{ cmd: "go", args: ["test", "-race", "./..."], cwd: sdkGoDir }],
      },
    ],
    skippedMessages: [],
  };
}

export function buildSdkTasks(repoRoot) {
  const serverDir = path.join(repoRoot, "server");
  const sdkGoDir = path.join(repoRoot, "sdk/go");
  const sdkPyDir = path.join(repoRoot, "sdk/python");

  const tasks = [
    {
      id: "sdk-go",
      steps: [
        {
          cmd: "go",
          args: ["build", "-o", ".build/golangci-lint", "github.com/golangci/golangci-lint/v2/cmd/golangci-lint"],
          cwd: serverDir,
        },
        {
          cmd: "go",
          args: ["run", "./internal/tools/commentlint", "../sdk/go"],
          cwd: serverDir,
        },
        { cmd: "go", args: ["vet", "./..."], cwd: sdkGoDir },
        {
          cmd: "../../server/.build/golangci-lint",
          args: ["run", "--config", "../../server/.golangci.yml", "./..."],
          cwd: sdkGoDir,
        },
        { cmd: "go", args: ["test", "./..."], cwd: sdkGoDir },
      ],
    },
    {
      id: "sdk-python",
      steps: [
        { cmd: process.execPath, args: ["scripts/check-comments.mjs", "sdk/python"], cwd: repoRoot },
        { cmd: "uv", args: ["sync", "--frozen", "--python", "3.10"], cwd: sdkPyDir },
        { cmd: "uv", args: ["run", "ruff", "check"], cwd: sdkPyDir },
        { cmd: "uv", args: ["run", "ruff", "format", "--check"], cwd: sdkPyDir },
        { cmd: "uv", args: ["run", "pyright"], cwd: sdkPyDir },
        { cmd: "uv", args: ["run", "pytest", "-q"], cwd: sdkPyDir },
      ],
    },
    {
      id: "sdk-typescript-prepare",
      steps: [
        { cmd: "pnpm", args: ["install", "--frozen-lockfile"], cwd: repoRoot },
        { cmd: "pnpm", args: ["-C", "sdk/typescript", "gen"], cwd: repoRoot },
      ],
    },
    {
      id: "sdk-typescript-typecheck",
      dependsOn: ["sdk-typescript-prepare"],
      steps: [{ cmd: "pnpm", args: ["-C", "sdk/typescript", "typecheck"], cwd: repoRoot }],
    },
    {
      id: "sdk-typescript-lint",
      dependsOn: ["sdk-typescript-prepare"],
      steps: [{ cmd: "pnpm", args: ["-C", "sdk/typescript", "lint"], cwd: repoRoot }],
    },
    {
      id: "sdk-typescript-test",
      dependsOn: ["sdk-typescript-prepare"],
      steps: [{ cmd: "pnpm", args: ["-C", "sdk/typescript", "test"], cwd: repoRoot }],
    },
    {
      id: "sdk-typescript-build",
      dependsOn: ["sdk-typescript-prepare"],
      steps: [{ cmd: "pnpm", args: ["-C", "sdk/typescript", "build"], cwd: repoRoot }],
    },
  ];

  return { tasks, skippedMessages: [] };
}

function validateTaskGraph(tasks) {
  const indexById = new Map();
  for (let i = 0; i < tasks.length; i++) {
    const id = tasks[i].id;
    if (indexById.has(id)) {
      throw new Error(`duplicate task id: ${id}`);
    }
    indexById.set(id, i);
  }

  const dependents = Array.from({ length: tasks.length }, () => []);
  const inDegree = new Array(tasks.length).fill(0);
  for (let i = 0; i < tasks.length; i++) {
    const seen = new Set();
    for (const depId of tasks[i].dependsOn || []) {
      if (!indexById.has(depId)) {
        throw new Error(`task ${tasks[i].id} depends on unknown task ${depId}`);
      }
      if (seen.has(depId)) continue;
      seen.add(depId);
      const depIdx = indexById.get(depId);
      dependents[depIdx].push(i);
      inDegree[i] += 1;
    }
  }

  const checkInDegree = inDegree.slice();
  const queue = [];
  for (let i = 0; i < tasks.length; i++) {
    if (checkInDegree[i] === 0) queue.push(i);
  }
  let visited = 0;
  while (queue.length > 0) {
    const idx = queue.shift();
    visited += 1;
    for (const next of dependents[idx]) {
      checkInDegree[next] -= 1;
      if (checkInDegree[next] === 0) queue.push(next);
    }
  }
  if (visited !== tasks.length) {
    throw new Error("cyclic task dependency detected");
  }
  return { dependents, inDegree };
}

function killChildTree(child, sig) {
  if (process.platform !== "win32" && typeof child.pid === "number" && child.pid > 0) {
    try {
      process.kill(-child.pid, sig);
      return;
    } catch {
      // fall back to direct child kill
    }
  }
  try {
    child.kill(sig);
  } catch {
    // ignore already-exited child
  }
}

function runStep(step, env, activeChildren, getCancelledSignal, killGraceMs) {
  const earlySig = getCancelledSignal();
  if (earlySig) {
    return Promise.resolve({ status: signalExitCode(earlySig), stdout: "", stderr: "" });
  }
  if (typeof step.fn === "function") {
    try {
      step.fn();
      return Promise.resolve({ status: 0, stdout: "", stderr: "" });
    } catch (err) {
      return Promise.resolve({ status: 1, stdout: "", stderr: `${err?.message || String(err)}\n` });
    }
  }
  return new Promise((resolve) => {
    const child = spawn(step.cmd, step.args, {
      cwd: step.cwd,
      env,
      detached: process.platform !== "win32",
      stdio: ["ignore", "pipe", "pipe"],
    });
    const entry = { killTimer: null };
    activeChildren.set(child, entry);

    const cleanup = () => {
      if (entry.killTimer) {
        clearTimeout(entry.killTimer);
        entry.killTimer = null;
      }
      activeChildren.delete(child);
    };

    let stdout = "";
    let stderr = "";
    child.stdout.setEncoding("utf8");
    child.stderr.setEncoding("utf8");
    child.stdout.on("data", (chunk) => {
      stdout += chunk;
    });
    child.stderr.on("data", (chunk) => {
      stderr += chunk;
    });
    child.on("error", (err) => {
      cleanup();
      resolve({ status: 1, stdout, stderr: `${stderr}${err.message}\n` });
    });
    child.on("close", (code, signal) => {
      cleanup();
      const status = code !== null ? code : signal ? signalExitCode(signal) : 0;
      resolve({ status, stdout, stderr });
    });

    const sigNow = getCancelledSignal();
    if (sigNow) {
      killChildTree(child, sigNow);
      entry.killTimer = setTimeout(() => killChildTree(child, "SIGKILL"), killGraceMs);
      entry.killTimer.unref();
    }
  });
}

export async function runTasks(
  tasks,
  { concurrency = 1, env = process.env, dryRun = false, killGraceMs = 2000 } = {},
) {
  const { dependents, inDegree } = validateTaskGraph(tasks);
  const results = new Array(tasks.length);
  if (dryRun) {
    for (let i = 0; i < tasks.length; i++) {
      const task = tasks[i];
      const summary = task.steps
        .map((s) => (s.display ? s.display : [s.cmd, ...(s.args || [])].join(" ")))
        .join(" && ");
      const depsNote = task.dependsOn?.length ? ` (after: ${task.dependsOn.join(", ")})` : "";
      results[i] = {
        id: task.id,
        status: 0,
        durationMs: 0,
        stdout: `[dry-run] ${task.id}${depsNote}: ${summary}\n`,
        stderr: "",
      };
    }
    Object.defineProperty(results, "cancelledSignal", { value: null, enumerable: false });
    return results;
  }

  if (tasks.length === 0) {
    Object.defineProperty(results, "cancelledSignal", { value: null, enumerable: false });
    return results;
  }

  const activeChildren = new Map();
  let cancelledSignal = null;
  let running = 0;
  let completed = 0;
  const states = new Array(tasks.length).fill("pending");
  const readyQueue = [];
  for (let i = 0; i < tasks.length; i++) {
    if (inDegree[i] === 0) {
      states[i] = "ready";
      readyQueue.push(i);
    }
  }

  const maxWorkers = Math.max(1, Math.min(concurrency, tasks.length));

  await new Promise((resolveAll) => {
    const finishIfDone = () => {
      if (running === 0 && completed === tasks.length) {
        resolveAll();
      }
    };

    const skipDependents = (failedIdx, failedId) => {
      const stack = [...dependents[failedIdx]];
      while (stack.length > 0) {
        const idx = stack.pop();
        if (states[idx] === "done" || states[idx] === "skipped" || states[idx] === "cancelled") {
          continue;
        }
        states[idx] = "skipped";
        results[idx] = {
          id: tasks[idx].id,
          status: 1,
          skipped: true,
          durationMs: 0,
          stdout: "",
          stderr: `[${tasks[idx].id}] skipped because dependency ${failedId} failed\n`,
        };
        completed += 1;
        for (const next of dependents[idx]) {
          stack.push(next);
        }
      }
    };

    const cancelRemaining = (sig) => {
      readyQueue.length = 0;
      const code = signalExitCode(sig);
      for (let i = 0; i < tasks.length; i++) {
        if (states[i] === "pending" || states[i] === "ready") {
          states[i] = "cancelled";
          results[i] = {
            id: tasks[i].id,
            status: code,
            cancelled: true,
            durationMs: 0,
            stdout: "",
            stderr: "",
          };
          completed += 1;
        }
      }
    };

    const launchTask = (idx) => {
      states[idx] = "running";
      running += 1;
      const task = tasks[idx];
      const started = Date.now();
      (async () => {
        let stdout = "";
        let stderr = "";
        let status = 0;
        for (const step of task.steps) {
          if (cancelledSignal) {
            status = signalExitCode(cancelledSignal);
            break;
          }
          const res = await runStep(step, env, activeChildren, () => cancelledSignal, killGraceMs);
          stdout += res.stdout;
          stderr += res.stderr;
          if (res.status !== 0) {
            status = res.status;
            break;
          }
        }
        results[idx] = { id: task.id, status, durationMs: Date.now() - started, stdout, stderr };
        states[idx] = "done";
        running -= 1;
        completed += 1;

        if (cancelledSignal) {
          cancelRemaining(cancelledSignal);
        } else if (status === 0) {
          for (const depIdx of dependents[idx]) {
            if (states[depIdx] !== "pending") continue;
            inDegree[depIdx] -= 1;
            if (inDegree[depIdx] === 0) {
              states[depIdx] = "ready";
              readyQueue.push(depIdx);
            }
          }
        } else {
          skipDependents(idx, task.id);
        }
        schedule();
      })();
    };

    const schedule = () => {
      if (cancelledSignal) {
        cancelRemaining(cancelledSignal);
        finishIfDone();
        return;
      }
      while (running < maxWorkers && readyQueue.length > 0) {
        const idx = readyQueue.shift();
        if (states[idx] !== "ready") continue;
        launchTask(idx);
      }
      finishIfDone();
    };

    const onSignal = (sig) => {
      if (!cancelledSignal) {
        cancelledSignal = sig;
      }
      cancelRemaining(cancelledSignal);
      for (const [child, entry] of activeChildren.entries()) {
        killChildTree(child, sig);
        if (!entry.killTimer) {
          entry.killTimer = setTimeout(() => killChildTree(child, "SIGKILL"), killGraceMs);
          entry.killTimer.unref();
        }
      }
      finishIfDone();
    };

    const onSigint = () => onSignal("SIGINT");
    const onSigterm = () => onSignal("SIGTERM");
    process.on("SIGINT", onSigint);
    process.on("SIGTERM", onSigterm);

    const cleanupSignals = () => {
      process.off("SIGINT", onSigint);
      process.off("SIGTERM", onSigterm);
    };

    const origResolve = resolveAll;
    resolveAll = () => {
      cleanupSignals();
      origResolve();
    };

    schedule();
  });

  Object.defineProperty(results, "cancelledSignal", { value: cancelledSignal, enumerable: false });
  return results;
}

async function main() {
  const mode = process.argv[2];
  const builders = {
    gen: () => buildGenTasks(defaultRepoRoot, process.env),
    lint: () => buildLintTasks(defaultRepoRoot, process.env),
    test: () => buildTestTasks(defaultRepoRoot, process.env),
    "test-race": () => buildTestRaceTasks(defaultRepoRoot, process.env),
    sdk: () => buildSdkTasks(defaultRepoRoot, process.env),
  };
  if (!Object.hasOwn(builders, mode)) {
    console.error("Usage: node scripts/run-parallel-tasks.mjs <gen|lint|test|test-race|sdk>");
    process.exitCode = 2;
    return;
  }
  const concurrency = resolveConcurrency(process.env);
  const dryRun = process.env.DRY_RUN === "1";
  const { tasks, skippedMessages } = builders[mode]();

  for (const msg of skippedMessages) {
    console.log(msg);
  }

  const started = Date.now();
  const results = await runTasks(tasks, { concurrency, env: process.env, dryRun });
  if (results.cancelledSignal) {
    console.error(`[${mode}] interrupted by ${results.cancelledSignal}`);
    process.exitCode = signalExitCode(results.cancelledSignal);
    return;
  }

  let failed = false;
  for (const r of results) {
    if (r.stdout) process.stdout.write(r.stdout);
    if (r.stderr) process.stderr.write(r.stderr);
    if (r.status !== 0) {
      failed = true;
      console.error(`[${mode}] FAIL ${r.id} (${(r.durationMs / 1000).toFixed(2)}s, exit=${r.status})`);
    }
  }
  if (!dryRun) {
    const totalSec = ((Date.now() - started) / 1000).toFixed(2);
    const summary = results.map((r) => `${r.id}=${(r.durationMs / 1000).toFixed(1)}s`).join(" ");
    console.log(`[${mode}] ${failed ? "FAILED" : "ok"} in ${totalSec}s (jobs=${concurrency}): ${summary}`);
  }
  process.exitCode = failed ? 1 : 0;
}

if (process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  main();
}
