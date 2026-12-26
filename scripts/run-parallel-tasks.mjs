#!/usr/bin/env node

import { spawn, spawnSync } from "node:child_process";
import { copyFileSync, existsSync, mkdirSync, readdirSync } from "node:fs";
import { availableParallelism } from "node:os";
import path from "node:path";
import { fileURLToPath } from "node:url";

const scriptDir = path.dirname(fileURLToPath(import.meta.url));
const defaultRepoRoot = path.resolve(scriptDir, "..");

export function splitCommandString(raw) {
  const parts = [];
  let cur = "";
  let quote = null;
  let escaped = false;
  for (let i = 0; i < raw.length; i++) {
    const ch = raw[i];
    if (escaped) {
      cur += ch;
      escaped = false;
      continue;
    }
    if (quote === "'") {
      if (ch === "'") quote = null;
      else cur += ch;
      continue;
    }
    if (quote === '"') {
      if (ch === '"') quote = null;
      else if (ch === "\\") escaped = true;
      else cur += ch;
      continue;
    }
    if (ch === "\\") {
      escaped = true;
    } else if (ch === "'" || ch === '"') {
      quote = ch;
    } else if (/\s/.test(ch)) {
      if (cur.length > 0) {
        parts.push(cur);
        cur = "";
      }
    } else {
      cur += ch;
    }
  }
  if (escaped || quote !== null) {
    throw new Error(`unterminated quote or escape in command: ${raw}`);
  }
  if (cur.length > 0) parts.push(cur);
  if (parts.length === 0) {
    throw new Error("empty command string");
  }
  return { cmd: parts[0], args: parts.slice(1) };
}

export function commandExists(name, env = process.env) {
  const checker = process.platform === "win32" ? "where" : "which";
  const res = spawnSync(checker, [name], { env, stdio: "ignore" });
  return res.status === 0;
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
          cmd: "go",
          args: ["tool", "oapi-codegen", "-config", "api/oapi-codegen.yaml", ".build/openapi.server.yaml"],
          cwd: serverDir,
        },
      ],
    },
    {
      id: "openapi-sdk-go",
      steps: [
        {
          cmd: "go",
          args: ["tool", "oapi-codegen", "-config", "../sdk/go/oapi-codegen.yaml", "api/openapi.yaml"],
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
      id: "mgdigest",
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
      id: "proto",
      steps: [
        { cmd: buf.cmd, args: [...buf.args, "lint"], cwd: protoDir },
        { cmd: buf.cmd, args: [...buf.args, "generate"], cwd: protoDir },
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
      steps: [{ cmd: factoryctl.cmd, args: [...factoryctl.args, "check", "--repo", ".."], cwd: serverDir }],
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

function runStep(step, env, activeChildren) {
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
      stdio: ["ignore", "pipe", "pipe"],
    });
    activeChildren.add(child);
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
      activeChildren.delete(child);
      resolve({ status: 1, stdout, stderr: `${stderr}${err.message}\n` });
    });
    child.on("close", (code, signal) => {
      activeChildren.delete(child);
      resolve({ status: code ?? (signal ? 1 : 0), stdout, stderr });
    });
  });
}

export async function runTasks(tasks, { concurrency, env = process.env, dryRun = false } = {}) {
  const results = new Array(tasks.length);
  if (dryRun) {
    for (let i = 0; i < tasks.length; i++) {
      const task = tasks[i];
      const summary = task.steps
        .map((s) => (s.display ? s.display : [s.cmd, ...(s.args || [])].join(" ")))
        .join(" && ");
      results[i] = { id: task.id, status: 0, durationMs: 0, stdout: `[dry-run] ${task.id}: ${summary}\n`, stderr: "" };
    }
    return results;
  }

  const activeChildren = new Set();
  const forwardSignal = (sig) => {
    for (const child of activeChildren) {
      try {
        child.kill(sig);
      } catch {
        // ignore already-exited child
      }
    }
  };
  const onSigint = () => forwardSignal("SIGINT");
  const onSigterm = () => forwardSignal("SIGTERM");
  process.on("SIGINT", onSigint);
  process.on("SIGTERM", onSigterm);

  let nextIdx = 0;
  const workerCount = Math.min(concurrency, Math.max(1, tasks.length));
  try {
    await Promise.all(
      Array.from({ length: workerCount }, async () => {
        while (true) {
          const idx = nextIdx++;
          if (idx >= tasks.length) return;
          const task = tasks[idx];
          const started = Date.now();
          let stdout = "";
          let stderr = "";
          let status = 0;
          for (const step of task.steps) {
            const res = await runStep(step, env, activeChildren);
            stdout += res.stdout;
            stderr += res.stderr;
            if (res.status !== 0) {
              status = res.status;
              break;
            }
          }
          results[idx] = { id: task.id, status, durationMs: Date.now() - started, stdout, stderr };
        }
      }),
    );
  } finally {
    process.off("SIGINT", onSigint);
    process.off("SIGTERM", onSigterm);
  }
  return results;
}

async function main() {
  const mode = process.argv[2];
  if (mode !== "gen" && mode !== "lint") {
    console.error("Usage: node scripts/run-parallel-tasks.mjs <gen|lint>");
    process.exit(2);
  }
  const concurrency = resolveConcurrency(process.env);
  const dryRun = process.env.DRY_RUN === "1";
  const { tasks, skippedMessages } =
    mode === "gen" ? buildGenTasks(defaultRepoRoot, process.env) : buildLintTasks(defaultRepoRoot, process.env);

  for (const msg of skippedMessages) {
    console.log(msg);
  }

  const started = Date.now();
  const results = await runTasks(tasks, { concurrency, env: process.env, dryRun });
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
  process.exit(failed ? 1 : 0);
}

if (process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  main();
}
