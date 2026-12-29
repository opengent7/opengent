#!/usr/bin/env node
// OpenGent 7-Layer Verification & Product Harness CLI（零第三方依赖，离线快速、跨端可执行）。
//
// 模式：
//   --mode fast       离线快速门禁（文档链接、Go conventions/domain/doccontract/proptest/migrations/gateway 凭据对等、工具链显式可见性；可选 --base <ref> 检查迁移 git diff）
//   --mode preflight  按当前变更执行差分内循环预检（支持 --base <ref> 与 --dry-run）
//   --mode inventory  双轨事实盘点（Code Track L1–L6 + Product Track Runtime/Sandbox/Eval 就绪度；仅输出客观事实，不打主观分）
//   --mode changed    按当前变更（已提交 + 暂存 + 工作区 + 未跟踪）路由到双轨不变量、内循环命令与未决止停检查（传 --base <ref> 时一并核验合并迁移不可变）
//   --mode int        按风险 Profile 运行白名单集成测试（--profile security|provider|recovery|runtime；解析 go test -json 防止零匹配假绿；支持 --dry-run）
//
// 通用结果语义与退出码：
//   PASS (0)    所有必需项实际执行且满足断言
//   FAIL (1)    至少一项检测到确定性违反
//   BLOCKED (2) 必需工具、Docker、发布标签或 git 基线缺失（绝不静默假绿或回退 HEAD~1）
//   NOT RUN     本轮显式未选中的检查项

import { spawn, spawnSync } from "node:child_process";
import { accessSync, constants, existsSync, lstatSync, mkdtempSync, readdirSync, readFileSync, realpathSync, rmSync, statSync, writeFileSync } from "node:fs";
import { availableParallelism, devNull, tmpdir } from "node:os";
import { delimiter, dirname, join, relative, resolve } from "node:path";
import { fileURLToPath, pathToFileURL } from "node:url";

export const EXIT_PASS = 0;
export const EXIT_FAIL = 1;
export const EXIT_BLOCKED = 2;

export const INT_PROFILES = Object.freeze({
  security: {
    description: "权限矩阵、密钥红线、Break-glass、Gateway 鉴权、模型网关吊销与出站拦截",
    tests: [
      { name: "TestAuthzMatrix", kind: "real-pg" },
      { name: "TestSecretRedLines", kind: "real-pg" },
      { name: "TestBreakGlass", kind: "real-pg" },
      { name: "TestConnectAndGatewayAuth", kind: "real-pg" },
      { name: "TestModelGatewayRevocation", kind: "real-pg" },
      { name: "TestEgressBlocks", kind: "real-pg" },
    ],
  },
  provider: {
    description: "Provider 一致性契约（Docker Node 为真实本机容器；Daytona / Vercel / E2BWire 为 Fake 替身，不等同真实云验收）",
    tests: [
      { name: "TestProviderConformanceDockerNode", kind: "real-docker" },
      { name: "TestDaytonaConformanceFake", kind: "fake" },
      { name: "TestVercelConformanceFake", kind: "fake" },
      { name: "TestProviderConformanceE2BWire", kind: "fake" },
    ],
  },
  recovery: {
    description: "重建恢复、零数据丢失、快照状态机与租户删除保护（D-068）",
    tests: [
      { name: "TestRebuildRecoverySurvivesRepeatedFailure", kind: "real-pg" },
      { name: "TestSandboxRebuildNeverLosesData", kind: "real-pg" },
      { name: "TestInstanceSnapshotAndRebuildStateMachine", kind: "real-pg" },
      { name: "TestTenantDeletionPreservesUnfinishedRecovery", kind: "real-pg" },
    ],
  },
  runtime: {
    description: "Runtime 发布验证门禁、灰度回滚与加固容器进程边界",
    tests: [
      { name: "TestRuntimeVerificationGate", kind: "real-pg" },
      { name: "TestRuntimeRollouts", kind: "real-pg" },
      { name: "TestRuntimeProcessesInHardenedContainer", kind: "real-docker" },
    ],
  },
});

export const SURFACE_ROUTES = Object.freeze([
  {
    id: "migrations-store",
    match: (p) => p.startsWith("server/internal/store/"),
    surface: "Store / SQL Migrations / RLS",
    verdict: "Codebase (L2/L3)",
    invariants: [
      "已合并迁移绝对不可修改、删除或重命名（migrations.sum + git diff 双保险）",
      "新迁移仅追加 migrations.sum 且两步前向兼容，保持租户 RLS 全覆盖",
    ],
    commands: [
      "cd server && go test ./internal/store -run '^TestMigrations'",
      "cd server && go test -short ./internal/store/...",
    ],
    redLine: "Migrations / RLS",
  },
  {
    id: "gateway-egress",
    match: (p) =>
      p.startsWith("server/internal/gateway/") ||
      p.startsWith("server/internal/modelgateway/") ||
      p.startsWith("server/internal/egress/"),
    surface: "Gateway / Model Gateway (/m/, /p/) / Egress",
    verdict: "Codebase + Product Security (L2/L3/L5)",
    invariants: [
      "转发至实例前必须剥离 X-OpenGent-Authorization、og_ticket、og_gw、og_pv",
      "/p/ 流式转发不缓冲正文；/m/ 严格遵守 D-076 / D-129 默认元数据留存与 D-142 关闭清库",
      "永不放行云元数据地址，私网默认拒绝，绝不记录或回显明文凭据",
    ],
    commands: [
      "cd server && go test -short ./internal/gateway/... ./internal/modelgateway/... ./internal/egress/...",
      "make harness-int PROFILE=security",
    ],
    redLine: "Gateway auth & egress / D-129 / D-142 / D-144",
  },
  {
    id: "runtime-oginit",
    match: (p) =>
      p.startsWith("server/internal/oginit/") ||
      p.startsWith("server/internal/runtimeagent/") ||
      p.startsWith("runtime/") ||
      p.includes("runtime_verification") ||
      p.includes("runtime_rollout"),
    surface: "Runtime / og-init / Verification & Rollout",
    verdict: "RuntimeVerification (deterministic only; never mix stochastic AgentEval)",
    invariants: [
      "RuntimeVerification 与 AgentEval 裁决面硬隔离（depguard 禁止导入 internal/eval）",
      "个人订阅登录默认阻断（R8 / D-131），仅允许经 D-129 双层开关放行白名单驱动",
      "验证证据须绑定 digest/版本，缺项/超时/跳过均不得自动晋升",
    ],
    commands: [
      "cd server && go test -short ./internal/oginit/... ./internal/runtimeagent/...",
      "make harness-int PROFILE=runtime",
    ],
    redLine: "Audit & capabilities / D-070 / R8",
  },
  {
    id: "provider-sandbox-lifecycle",
    match: (p) =>
      p.startsWith("server/internal/provider/") ||
      p.startsWith("server/internal/lifecycle/") ||
      p.startsWith("server/internal/nodeagent/") ||
      p.startsWith("server/internal/operator/") ||
      p.startsWith("server/internal/tunnel/"),
    surface: "Provider / Sandbox / Lifecycle / NodeAgent / Tunnel",
    verdict: "ProviderConformance + Lifecycle Fencing (L3/L4/L5)",
    invariants: [
      "旧运行代次不得停止新实例，未确认 Stop 不得提前释放恢复保护（D-068）",
      "Sandbox 新增能力须在 provider.Capabilities 声明并配套 providertest 契约用例",
      "模拟/Fake 通过不得冒充真实云沙箱或 K8s 验收；Compute Fleet 扩缩容与回收受 D-149（PRD §8.9）约束",
    ],
    commands: [
      "cd server && go test -short ./internal/domain/... ./internal/lifecycle/... ./internal/nodeagent/... ./internal/provider/sandbox/...",
      "make harness-int PROFILE=recovery",
    ],
    redLine: "D-068 / D-149",
  },
  {
    id: "agent-eval",
    match: (p) => p.startsWith("server/internal/eval/"),
    surface: "AgentEval (D-144 M3/M4)",
    verdict: "AgentEval (advisory by default; strictly isolated from RuntimeVerification & Fleet)",
    invariants: [
      "双向 depguard 隔离：internal/eval 禁止导入 Fleet/Provider/Operator/Service，RV 禁止导入 internal/eval",
      "#31 社区订阅插件仅经只追加 plugin_eval_approvals 固定摘要准入，默认并发 1，撤销/摘要漂移立即阻断试炼",
      "三层正文采集（platform.allow_body_capture && tenant.eval_body_capture && suite.capture_enabled）仅限 mTLS ephemeral 试炼，排除虚拟 Key，关闭同事务清库 + epoch fencing",
    ],
    commands: [
      "cd server && go test -race ./internal/eval/...",
      "cd server && go tool golangci-lint run ./internal/eval/...",
    ],
    redLine: "D-129 / D-142 / D-144 / D-148 / D-149",
  },
  {
    id: "snapshots-secrets",
    match: (p) => p.startsWith("server/internal/snapshot/") || p.startsWith("server/internal/secret/"),
    surface: "Snapshots / Secrets",
    verdict: "Codebase + Data Protection (L3/L5)",
    invariants: [
      "快照保持实例级数据密钥加密与 D-058 不跨实例去重（跨实例共享需显式决策）",
      "密钥信封加密、只写不回显明文（仅 last4）",
    ],
    commands: [
      "cd server && go test -short ./internal/snapshot/... ./internal/secret/...",
      "make harness-int PROFILE=recovery",
    ],
    redLine: "Secrets & privacy / D-058 / D-068",
  },
  {
    id: "api-http-service",
    match: (p) =>
      p.startsWith("server/api/") ||
      p.startsWith("server/internal/http/") ||
      p.startsWith("server/internal/service/") ||
      p.startsWith("server/internal/domain/") ||
      p.startsWith("sdk/"),
    surface: "OpenAPI / HTTP / Service / Domain / SDK",
    verdict: "Codebase Contract (L1/L2/L3)",
    invariants: [
      "Spec-first（改 openapi.yaml -> make gen -> 实现），禁止删改已发布 operationId",
      "所有写入与敏感读取调用 audit.Record；handler 不直接依赖 store/sqlc 类型",
    ],
    commands: [
      "cd server && go test -short ./internal/domain/... ./internal/http/... ./internal/service/...",
      "make api-compat",
    ],
    redLine: "Spec-first APIs / Audit / Clean layering",
  },
  {
    id: "admin-web",
    match: (p) => p.startsWith("admin-web/"),
    surface: "Admin Web (React 19 + Vite+ + Base UI)",
    verdict: "Codebase UI + E2E (L2/L3)",
    invariants: [
      "通过 typecheck、vp lint、fmt:check 与 i18n 键一致性检查",
      "路由/弹窗/导航流程变更须补跑对应 Playwright E2E spec",
    ],
    commands: [
      "make harness-preflight BASE=origin/main",
    ],
    redLine: "Fast inner-loop / i18n parity",
  },
  {
    id: "t3code-submodule",
    match: (p) => p === "t3code" || p.startsWith("t3code/"),
    surface: "T3 Code Submodule (Local-First + OPENGENT_REMOTE Coexistence)",
    verdict: "Submodule Fast Inner-Loop + Cross-Repo Contract (L2/L3)",
    invariants: [
      "保持本地模式零平台耦合（平台特性严格受 OPENGENT_REMOTE 门控），保留上游 MIT 许可证声明",
      "内循环与评审修订轮统一使用 ./scripts/t3code-fast-check.sh --fix [--browser]（勿在独立盲审收敛前反复空跑全量 pnpm check 或双模式生产构建）",
    ],
    commands: [
      "./scripts/t3code-fast-check.sh --fix",
      "./scripts/t3code-fast-check.sh --browser",
      "cd server && go test -short ./internal/gateway -run '^TestDesktopOriginAndHeadersCORSContract$'",
    ],
    redLine: "OPENGENT_REMOTE gating / Exact release sequence / Review-before-heavy-suite",
  },
  {
    id: "docs-harness-ci",
    match: (p) =>
      p.startsWith("docs/") ||
      p.startsWith(".agents/skills/") ||
      p.startsWith(".claude/skills/") ||
      p.startsWith(".github/workflows/") ||
      p.startsWith("scripts/") ||
      p.startsWith("server/internal/pkg/proptest/") ||
      p.startsWith("server/test/") ||
      p === "server/.golangci.yml" ||
      p === "AGENTS.md" ||
      p === "Makefile",
    surface: "Docs / Skills / Harness / CI",
    verdict: "Governance & Feedback Loop (L2/L6/L7)",
    invariants: [
      "遵守 docs/README.md 三行抬头、目录前缀、索引一致与 check-doc-links.mjs 门禁",
      "不擅自新增 D-xxx 编号或拍板 PRD §18.2 未决项；CI 改动须通过 workflows_test.go",
    ],
    commands: [
      "node scripts/check-doc-links.mjs",
      "node --test scripts/harness-audit.test.mjs",
      "cd server && go test -short . ./internal/doccontract",
    ],
    redLine: "Doc governance / Open decisions / L7 minimalism",
  },
]);

function defaultRepoRoot() {
  return resolve(dirname(fileURLToPath(import.meta.url)), "..");
}

export const GIT_HOOK_ENV_VARS = [
  "GIT_DIR",
  "GIT_WORK_TREE",
  "GIT_INDEX_FILE",
  "GIT_PREFIX",
  "GIT_OBJECT_DIRECTORY",
  "GIT_ALTERNATE_OBJECT_DIRECTORIES",
  "GIT_COMMON_DIR",
  "GIT_NAMESPACE",
  "GIT_CEILING_DIRECTORIES",
];

export function sanitizedGitEnv(env = process.env) {
  const copy = { ...env };
  for (const key of GIT_HOOK_ENV_VARS) {
    delete copy[key];
  }
  return copy;
}

export function sanitizedNodeTestEnv(env = process.env) {
  const copy = sanitizedGitEnv(env);
  delete copy.NODE_TEST_CONTEXT;
  delete copy.NODE_TEST_WORKER_ID;
  return copy;
}

const DEFAULT_CMD_MAX_BUFFER = 20 * 1024 * 1024;
const DEFAULT_KILL_GRACE_MS = 500;
export const DEFAULT_PREFLIGHT_CONCURRENCY = Math.max(3, Math.min(6, availableParallelism()));
const DEFAULT_GOLANGCI_LINT_CONCURRENCY = Math.max(1, Math.min(4, availableParallelism()));

function validateConcurrency(concurrency) {
  if (!Number.isSafeInteger(concurrency) || concurrency < 1) {
    throw new RangeError(`concurrency must be a positive safe integer, got ${String(concurrency)}`);
  }
  return concurrency;
}

function runCmd(cmd, args, { cwd, env } = {}) {
  const started = Date.now();
  const rawEnv = env ?? process.env;
  const effectiveEnv = cmd === "git" ? sanitizedGitEnv(rawEnv) : rawEnv;
  const res = spawnSync(cmd, args, {
    cwd,
    env: effectiveEnv,
    encoding: "utf8",
    maxBuffer: DEFAULT_CMD_MAX_BUFFER,
  });
  const durationMs = Date.now() - started;
  if (res.error) {
    return {
      ok: false,
      notFound: res.error.code === "ENOENT",
      status: null,
      stdout: res.stdout || "",
      stderr: res.stderr || String(res.error.message || res.error),
      durationMs,
    };
  }
  return {
    ok: res.status === 0,
    notFound: false,
    status: res.status,
    stdout: res.stdout || "",
    stderr: res.stderr || "",
    durationMs,
  };
}

export function runCmdAsync(
  cmd,
  args,
  { cwd, env, maxBuffer = DEFAULT_CMD_MAX_BUFFER, killGraceMs = DEFAULT_KILL_GRACE_MS } = {},
) {
  if (!Number.isSafeInteger(maxBuffer) || maxBuffer < 0) {
    throw new RangeError(`maxBuffer must be a non-negative safe integer, got ${String(maxBuffer)}`);
  }
  if (!Number.isSafeInteger(killGraceMs) || killGraceMs < 0) {
    throw new RangeError(`killGraceMs must be a non-negative safe integer, got ${String(killGraceMs)}`);
  }
  const started = Date.now();
  const rawEnv = env ?? process.env;
  const effectiveEnv = cmd === "git" ? sanitizedGitEnv(rawEnv) : rawEnv;
  return new Promise((resolvePromise) => {
    let settled = false;
    let overflowed = false;
    let totalBytes = 0;
    let killTimer = null;
    const stdoutChunks = [];
    const stderrChunks = [];
    const finish = (result) => {
      if (settled) return;
      settled = true;
      if (killTimer !== null) {
        clearTimeout(killTimer);
        killTimer = null;
      }
      resolvePromise(result);
    };
    let child;
    try {
      child = spawn(cmd, args, {
        cwd,
        env: effectiveEnv,
        stdio: ["ignore", "pipe", "pipe"],
      });
    } catch (err) {
      finish({
        ok: false,
        notFound: err?.code === "ENOENT",
        status: null,
        stdout: "",
        stderr: String(err?.message || err),
        durationMs: Date.now() - started,
      });
      return;
    }
    const triggerOverflowTermination = () => {
      try {
        child.kill("SIGTERM");
      } catch {
        // child may have already exited
      }
      killTimer = setTimeout(() => {
        try {
          child.kill("SIGKILL");
        } catch {
          // child may have already exited
        }
      }, killGraceMs);
    };
    const onData = (chunks) => (chunk) => {
      if (overflowed) return;
      const remaining = maxBuffer - totalBytes;
      if (chunk.length > remaining) {
        if (remaining > 0) {
          chunks.push(chunk.subarray(0, remaining));
          totalBytes = maxBuffer;
        }
        overflowed = true;
        triggerOverflowTermination();
        return;
      }
      totalBytes += chunk.length;
      chunks.push(chunk);
    };
    child.stdout?.on("data", onData(stdoutChunks));
    child.stderr?.on("data", onData(stderrChunks));
    child.on("error", (err) => {
      const capturedStderr = Buffer.concat(stderrChunks).toString("utf8");
      const overflowMsg = `maxBuffer (${maxBuffer} bytes) exceeded`;
      finish({
        ok: false,
        notFound: err?.code === "ENOENT",
        status: null,
        stdout: Buffer.concat(stdoutChunks).toString("utf8"),
        stderr: overflowed
          ? capturedStderr
            ? `${capturedStderr}\n${overflowMsg}`
            : overflowMsg
          : capturedStderr || String(err?.message || err),
        durationMs: Date.now() - started,
      });
    });
    child.on("close", (code, signal) => {
      const capturedStderr = Buffer.concat(stderrChunks).toString("utf8");
      if (overflowed) {
        const overflowMsg = `maxBuffer (${maxBuffer} bytes) exceeded`;
        finish({
          ok: false,
          notFound: false,
          status: null,
          stdout: Buffer.concat(stdoutChunks).toString("utf8"),
          stderr: capturedStderr ? `${capturedStderr}\n${overflowMsg}` : overflowMsg,
          durationMs: Date.now() - started,
        });
        return;
      }
      finish({
        ok: code === 0 && !signal,
        notFound: false,
        status: code,
        stdout: Buffer.concat(stdoutChunks).toString("utf8"),
        stderr: capturedStderr || (signal ? `terminated by signal ${signal}` : ""),
        durationMs: Date.now() - started,
      });
    });
  });
}

export function createConcurrencyLimiter(limit) {
  validateConcurrency(limit);
  let active = 0;
  const queue = [];
  return async function runLimited(fn) {
    if (active < limit) {
      active += 1;
    } else {
      await new Promise((resolve) => queue.push(resolve));
    }
    try {
      return await fn();
    } finally {
      const next = queue.shift();
      if (next) next();
      else active -= 1;
    }
  };
}

export async function runWithConcurrency(items, concurrency, worker) {
  validateConcurrency(concurrency);
  if (items.length === 0) return [];
  const limit = Math.min(concurrency, items.length);
  const results = new Array(items.length);
  let nextIndex = 0;
  async function loop() {
    while (true) {
      const idx = nextIndex++;
      if (idx >= items.length) return;
      results[idx] = await worker(items[idx], idx);
    }
  }
  await Promise.all(Array.from({ length: limit }, () => loop()));
  return results;
}

function isExecutableFile(candidate) {
  try {
    if (statSync(candidate).isFile()) {
      accessSync(candidate, constants.X_OK);
      return true;
    }
  } catch {
    // not present or not executable
  }
  return false;
}

function commandExists(cmd, env = process.env) {
  const rawPath = env && typeof env.PATH === "string" ? env.PATH : "";
  for (const dir of rawPath.split(delimiter)) {
    if (!dir) continue;
    if (isExecutableFile(join(dir, cmd))) return true;
  }
  return false;
}

export function parseGitDiffNameStatusZ(raw) {
  if (!raw) return [];
  const tokens = raw.split("\0");
  const out = [];
  for (let i = 0; i < tokens.length; ) {
    const status = tokens[i++];
    if (!status) continue;
    const code = status[0];
    if (code === "R" || code === "C") {
      const oldPath = tokens[i++] ?? "";
      const newPath = tokens[i++] ?? "";
      out.push({ status, code, path: oldPath, newPath });
    } else {
      const filePath = tokens[i++] ?? "";
      out.push({ status, code, path: filePath });
    }
  }
  return out;
}

export function checkGitMigrationImmutability(repoRoot, baseRef, { env = process.env } = {}) {
  const started = Date.now();
  const verify = runCmd("git", ["rev-parse", "--verify", "--quiet", `${baseRef}^{commit}`], { cwd: repoRoot, env });
  if (!verify.ok) {
    return {
      id: "git-migrations-immutable",
      layer: "L2",
      status: "BLOCKED",
      durationMs: Date.now() - started,
      command: `git rev-parse --verify ${baseRef}^{commit}`,
      reason: `git base ref ${JSON.stringify(baseRef)} is unavailable (refusing silent fallback to HEAD~1)`,
      violations: [],
    };
  }

  // Compare committed + staged + unstaged working tree against baseRef using --no-renames -z.
  const diff = runCmd(
    "git",
    ["diff", "--no-renames", "--name-status", "-z", baseRef, "--", "server/internal/store/migrations"],
    { cwd: repoRoot, env },
  );
  if (!diff.ok) {
    return {
      id: "git-migrations-immutable",
      layer: "L2",
      status: "BLOCKED",
      durationMs: Date.now() - started,
      command: `git diff --no-renames --name-status -z ${baseRef} -- server/internal/store/migrations`,
      reason: `git diff failed: ${diff.stderr.trim()}`,
      violations: [],
    };
  }

  const entries = parseGitDiffNameStatusZ(diff.stdout).filter((e) => e.path.endsWith(".sql"));
  const violations = entries
    .filter((e) => e.code !== "A")
    .map((e) => `${e.status} ${e.path}`);

  return {
    id: "git-migrations-immutable",
    layer: "L2",
    status: violations.length === 0 ? "PASS" : "FAIL",
    durationMs: Date.now() - started,
    command: `git diff --no-renames --name-status -z ${baseRef} -- server/internal/store/migrations`,
    reason:
      violations.length === 0
        ? `no merged migrations modified/deleted/renamed since ${baseRef} (${entries.length} added)`
        : `merged migration(s) altered relative to ${baseRef}: ${violations.join(", ")}`,
    violations,
  };
}

export function parseGoTestJson(raw) {
  const testStates = new Map();
  for (const line of String(raw || "").split("\n")) {
    const trimmed = line.trim();
    if (!trimmed.startsWith("{")) continue;
    let ev;
    try {
      ev = JSON.parse(trimmed);
    } catch {
      continue;
    }
    if (ev.Test) {
      const prev = testStates.get(ev.Test) || { actions: [], terminal: null, elapsed: null };
      prev.actions.push(ev.Action);
      if (ev.Action === "pass" || ev.Action === "fail" || ev.Action === "skip") {
        prev.terminal = ev.Action;
        if (typeof ev.Elapsed === "number") prev.elapsed = ev.Elapsed;
      }
      testStates.set(ev.Test, prev);
    }
  }
  return { testStates };
}

export function verifyAllowlistedTests(allowlist, rawJson) {
  const { testStates } = parseGoTestJson(rawJson);
  const results = [];
  let failed = false;
  for (const item of allowlist) {
    const state = testStates.get(item.name);
    const allowedSubSkips = new Set(
      (item.allowedSkippedSubtests || []).map((entry) =>
        typeof entry === "string" ? entry : entry.name,
      ),
    );
    const prefix = `${item.name}/`;
    const skippedSubtests = [];
    const allowedSkipped = [];
    const failedSubtests = [];
    for (const [testName, subState] of testStates.entries()) {
      if (!testName.startsWith(prefix)) continue;
      const suffix = testName.slice(prefix.length);
      if (subState.terminal === "fail") {
        failedSubtests.push(suffix);
      } else if (subState.terminal === "skip") {
        if (allowedSubSkips.has(suffix) || allowedSubSkips.has(testName)) {
          allowedSkipped.push(suffix);
        } else {
          skippedSubtests.push(suffix);
        }
      }
    }
    if (!state || !state.terminal) {
      failed = true;
      results.push({ name: item.name, kind: item.kind, status: "FAIL", reason: "did not execute (0-match or aborted)" });
    } else if (state.terminal === "pass") {
      if (failedSubtests.length > 0) {
        failed = true;
        results.push({
          name: item.name,
          kind: item.kind,
          status: "FAIL",
          reason: `subtest(s) failed: ${failedSubtests.join(", ")}`,
          failedSubtests,
        });
      } else if (skippedSubtests.length > 0) {
        failed = true;
        results.push({
          name: item.name,
          kind: item.kind,
          status: "FAIL",
          reason: `subtest(s) skipped: ${skippedSubtests.join(", ")} (allowlisted subtests must run)`,
          skippedSubtests,
        });
      } else {
        const entry = { name: item.name, kind: item.kind, status: "PASS", elapsedSec: state.elapsed };
        if (allowedSkipped.length > 0) entry.allowedSkippedSubtests = allowedSkipped;
        results.push(entry);
      }
    } else if (state.terminal === "skip") {
      failed = true;
      results.push({ name: item.name, kind: item.kind, status: "FAIL", reason: "skipped (allowlisted test must run)" });
    } else {
      failed = true;
      results.push({ name: item.name, kind: item.kind, status: "FAIL", reason: `terminal state=${state.terminal}` });
    }
  }
  return { ok: !failed, results };
}

function walkFiles(dir, predicate, out = []) {
  if (!existsSync(dir)) return out;
  for (const entry of readdirSync(dir, { withFileTypes: true })) {
    const full = join(dir, entry.name);
    if (entry.isDirectory()) {
      if (entry.name === "node_modules" || entry.name === ".git" || entry.name === "dist" || entry.name === ".build") {
        continue;
      }
      walkFiles(full, predicate, out);
    } else if (predicate(full, entry.name)) {
      out.push(full);
    }
  }
  return out;
}

function countLines(filePath) {
  const raw = readFileSync(filePath, "utf8");
  if (!raw) return 0;
  return raw.split("\n").length;
}

export function collectInventory(repoRoot) {
  const head = runCmd("git", ["rev-parse", "--short", "HEAD"], { cwd: repoRoot });
  const statusPorcelain = runCmd("git", ["status", "--porcelain", "-z"], { cwd: repoRoot });
  const dirtyEntries = statusPorcelain.ok ? statusPorcelain.stdout.split("\0").filter(Boolean) : [];
  const t3codeDirty = dirtyEntries.some((line) => line.slice(3) === "t3code" || line.slice(3).startsWith("t3code/"));

  // Code Track facts
  const serviceDir = join(repoRoot, "server/internal/service");
  const serviceGo = existsSync(serviceDir)
    ? readdirSync(serviceDir).filter((f) => f.endsWith(".go"))
    : [];
  const serviceProd = serviceGo.filter((f) => !f.endsWith("_test.go"));
  const serviceTests = serviceGo.filter((f) => f.endsWith("_test.go"));
  const topServiceFiles = serviceProd
    .map((f) => ({ file: `server/internal/service/${f}`, lines: countLines(join(serviceDir, f)) }))
    .sort((a, b) => b.lines - a.lines)
    .slice(0, 5);

  const serverGoTests = walkFiles(join(repoRoot, "server"), (_, name) => name.endsWith("_test.go"));
  const propTestFiles = serverGoTests
    .filter((f) => f.endsWith("_prop_test.go"))
    .map((f) => relative(repoRoot, f))
    .sort();
  const modelCheckFiles = serverGoTests
    .filter((f) => f.includes("modelcheck") || f.endsWith("lifecycle_invariants_test.go"))
    .map((f) => relative(repoRoot, f))
    .sort();

  const fuzzTargets = [];
  for (const tf of serverGoTests) {
    const content = readFileSync(tf, "utf8");
    for (const m of content.matchAll(/^func\s+(Fuzz[A-Za-z0-9_]+)\s*\(/gm)) {
      fuzzTargets.push(`${relative(repoRoot, tf)}:${m[1]}`);
    }
  }
  fuzzTargets.sort();

  const migrationsDir = join(repoRoot, "server/internal/store/migrations");
  const migrationsSqlCount = existsSync(migrationsDir)
    ? readdirSync(migrationsDir).filter((f) => f.endsWith(".sql")).length
    : 0;
  const migrationsSumPath = join(repoRoot, "server/internal/store/migrations.sum");
  const migrationsSumCount = existsSync(migrationsSumPath)
    ? readFileSync(migrationsSumPath, "utf8")
        .split("\n")
        .map((l) => l.trim())
        .filter((l) => l && !l.startsWith("#")).length
    : 0;

  const docFiles = walkFiles(join(repoRoot, "docs"), (_, name) => name.endsWith(".md"));
  const docContractDocs = docFiles
    .filter((f) => readFileSync(f, "utf8").includes("<!-- doccontract:"))
    .map((f) => relative(repoRoot, f))
    .sort();

  const adminWebSrcTests = walkFiles(join(repoRoot, "admin-web/src"), (_, name) => /\.test\.tsx?$/.test(name));
  const adminWebE2ESpecs = walkFiles(join(repoRoot, "admin-web/e2e"), (_, name) => /\.spec\.ts$/.test(name));

  // Product Track facts
  const sandboxDir = join(repoRoot, "server/internal/provider/sandbox");
  const sandboxDrivers = existsSync(sandboxDir)
    ? readdirSync(sandboxDir, { withFileTypes: true })
        .filter((d) => d.isDirectory() && d.name !== "e2bwire")
        .map((d) => d.name)
        .sort()
    : [];

  const switchesPath = join(repoRoot, "docs/runtime/spec-opt-in-switches.md");
  let optInSwitchCount = 0;
  if (existsSync(switchesPath)) {
    const raw = readFileSync(switchesPath, "utf8");
    const m = raw.match(/<!-- doccontract:switches:start -->([\s\S]*?)<!-- doccontract:switches:end -->/);
    if (m) {
      optInSwitchCount = m[1]
        .split("\n")
        .map((l) => l.trim())
        .filter((l) => l.startsWith("| `")).length;
    }
  }

  const prdPath = join(repoRoot, "docs/design/prd-opengent.md");
  const prdOpenItems = [];
  let prdOpenItemsParsed = false;
  if (existsSync(prdPath)) {
    const raw = readFileSync(prdPath, "utf8");
    const secStart = raw.indexOf("### 18.2");
    if (secStart >= 0) {
      const nextSec = raw.indexOf("\n---", secStart);
      const sec182 = nextSec > secStart ? raw.slice(secStart, nextSec) : raw.slice(secStart);
      const openIdx = sec182.indexOf("新的待决问题：");
      if (openIdx >= 0) {
        prdOpenItemsParsed = true;
        const tail = sec182.slice(openIdx);
        for (const m of tail.matchAll(/^\|\s*(\d+)\s*\|/gm)) {
          prdOpenItems.push(`#${m[1]}`);
        }
      } else if (sec182.includes("当前无待决问题")) {
        prdOpenItemsParsed = true;
      }
    }
  }

  const designDir = join(repoRoot, "docs/design");
  const designPlanDocs = existsSync(designDir)
    ? readdirSync(designDir)
        .filter((f) => f.startsWith("plan-") && f.endsWith(".md"))
        .sort()
        .map((f) => {
          const headText = readFileSync(join(designDir, f), "utf8").split("\n").slice(0, 12).join("\n");
          const statusMatch = headText.match(/^>\s*状态：(.+)$/m);
          return { file: `docs/design/${f}`, status: statusMatch ? statusMatch[1].trim() : "unknown" };
        })
    : [];

  const golangciPath = join(repoRoot, "server/.golangci.yml");
  const golangciRaw = existsSync(golangciPath) ? readFileSync(golangciPath, "utf8") : "";
  const evalGuardPresent = golangciRaw.includes("runtime-verification-no-eval");
  const evalFleetGuardPresent = golangciRaw.includes("eval-no-fleet-or-infra");

  const agentsSkillsDir = join(repoRoot, ".agents/skills");
  const claudeSkillsDir = join(repoRoot, ".claude/skills");
  const skillSymlinks = existsSync(agentsSkillsDir)
    ? readdirSync(agentsSkillsDir, { withFileTypes: true })
        .filter((d) => d.isDirectory())
        .map((d) => {
          const claudePath = join(claudeSkillsDir, d.name);
          let linked = false;
          try {
            linked = lstatSync(claudePath).isSymbolicLink() && statSync(claudePath).isDirectory();
          } catch {
            linked = false;
          }
          return { skill: d.name, claudeSymlinkValid: linked };
        })
        .sort((a, b) => a.skill.localeCompare(b.skill))
    : [];

  const selfcheckPath = join(repoRoot, "server/internal/oginit/selfcheck.go");
  const tags = runCmd("git", ["tag", "--list", "v*", "--sort=-v:refname"], { cwd: repoRoot });
  const latestReleaseTag = tags.ok ? tags.stdout.split("\n").map((s) => s.trim()).filter(Boolean)[0] || null : null;

  return {
    repo: {
      gitHead: head.ok ? head.stdout.trim() : null,
      dirtyFilesCount: dirtyEntries.length,
      t3codeDirty,
      latestReleaseTag,
    },
    codeTrack: {
      serviceProdFiles: serviceProd.length,
      serviceTestFiles: serviceTests.length,
      topServiceFiles,
      migrationsSqlCount,
      migrationsSumCount,
      migrationsSumParity: migrationsSqlCount === migrationsSumCount,
      propTestFilesCount: propTestFiles.length,
      adminWebPropTestPresent: existsSync(join(repoRoot, "admin-web/src/test/proptest.ts")),
      fuzzTargetsCount: fuzzTargets.length,
      modelCheckFiles,
      docContractDocs,
      adminWebTestFilesCount: adminWebSrcTests.length,
      adminWebE2ESpecsCount: adminWebE2ESpecs.length,
      evalImportGuardPresent: evalGuardPresent,
      evalFleetGuardPresent,
      providerFaultyPresent: existsSync(join(repoRoot, "server/internal/provider/faulty")),
      weeklyHarnessWorkflowPresent: existsSync(join(repoRoot, ".github/workflows/harness-weekly.yml")),
    },
    productTrack: {
      sandboxDrivers,
      optInSwitchCount,
      prdOpenItems,
      prdOpenItemsParsed,
      selfcheckExists: existsSync(selfcheckPath),
      runVerifyPresent: existsSync(join(repoRoot, "server/internal/oginit/verify.go")),
      replayGatewayPluginPresent: existsSync(join(repoRoot, "server/internal/modelgateway/replay")),
      evalPackagePresent: existsSync(join(repoRoot, "server/internal/eval")),
      designPlanDocs,
      skillSymlinks,
    },
  };
}

export function classifyChangedFiles(files) {
  const matched = [];
  const unmatched = [];
  const routeHits = new Map();
  for (const f of files) {
    let hitAny = false;
    for (const route of SURFACE_ROUTES) {
      if (route.match(f)) {
        hitAny = true;
        if (!routeHits.has(route.id)) {
          routeHits.set(route.id, { route, files: [] });
        }
        routeHits.get(route.id).files.push(f);
      }
    }
    if (!hitAny) unmatched.push(f);
  }
  for (const { route, files: rFiles } of routeHits.values()) {
    matched.push({
      id: route.id,
      surface: route.surface,
      verdict: route.verdict,
      redLine: route.redLine,
      invariants: route.invariants,
      commands: route.commands,
      files: rFiles.sort(),
    });
  }
  return { matched, unmatched: unmatched.sort() };
}

function probeGitHeadState(repoRoot, { env = process.env } = {}) {
  const gitEnv = sanitizedGitEnv(env);
  const inside = runCmd("git", ["rev-parse", "--is-inside-work-tree"], { cwd: repoRoot, env: gitEnv });
  if (!inside.ok || inside.stdout.trim() !== "true") {
    return {
      ok: false,
      hasHead: false,
      reason: `git working tree discovery failed in ${JSON.stringify(repoRoot)}: ${summarizeStderr(inside)}`,
    };
  }
  const topRes = runCmd("git", ["rev-parse", "--show-toplevel"], { cwd: repoRoot, env: gitEnv });
  const topRaw = topRes.stdout.trim();
  if (!topRes.ok || !topRaw) {
    return {
      ok: false,
      hasHead: false,
      reason: `git top-level discovery failed in ${JSON.stringify(repoRoot)}: ${summarizeStderr(topRes)}`,
    };
  }
  let canonRoot = "";
  let canonTop = "";
  try {
    canonRoot = realpathSync(repoRoot);
    canonTop = realpathSync(topRaw);
  } catch (err) {
    return {
      ok: false,
      hasHead: false,
      reason: `git top-level path canonicalization failed in ${JSON.stringify(repoRoot)}: ${String(err)}`,
    };
  }
  if (canonRoot !== canonTop) {
    return {
      ok: false,
      hasHead: false,
      reason: `${JSON.stringify(repoRoot)} is not an initialized git repository root (resolved top-level ${JSON.stringify(canonTop)})`,
    };
  }
  const headCommit = runCmd("git", ["rev-parse", "--verify", "--quiet", "HEAD^{commit}"], { cwd: repoRoot, env: gitEnv });
  if (headCommit.ok) {
    return { ok: true, hasHead: true, reason: "" };
  }
  if (headCommit.status !== 1) {
    return {
      ok: false,
      hasHead: false,
      reason: `git HEAD commit verification failed in ${JSON.stringify(repoRoot)}: ${summarizeStderr(headCommit)}`,
    };
  }
  const symrefRes = runCmd("git", ["symbolic-ref", "-q", "HEAD"], { cwd: repoRoot, env: gitEnv });
  const symref = symrefRes.stdout.trim();
  if (!symrefRes.ok || !symref) {
    return {
      ok: false,
      hasHead: false,
      reason: `git HEAD discovery failed in ${JSON.stringify(repoRoot)}: ${summarizeStderr(symrefRes)}`,
    };
  }
  const refCheck = runCmd("git", ["for-each-ref", "--format=%(refname)", "--", symref], { cwd: repoRoot, env: gitEnv });
  if (!refCheck.ok) {
    return {
      ok: false,
      hasHead: false,
      reason: `git branch ref verification failed for ${JSON.stringify(symref)} in ${JSON.stringify(repoRoot)}: ${summarizeStderr(refCheck)}`,
    };
  }
  if (refCheck.stdout.trim() !== "") {
    return {
      ok: false,
      hasHead: false,
      reason: `git HEAD commit verification failed on populated branch ${JSON.stringify(symref)} in ${JSON.stringify(repoRoot)}`,
    };
  }
  return { ok: true, hasHead: false, reason: "" };
}

function collectChangedFiles(repoRoot, baseRef, { env = process.env } = {}) {
  const gitEnv = sanitizedGitEnv(env);
  const headState = probeGitHeadState(repoRoot, { env: gitEnv });
  if (!headState.ok) {
    return {
      ok: false,
      reason: headState.reason,
      files: [],
    };
  }

  const files = new Set();
  if (baseRef) {
    const verify = runCmd("git", ["rev-parse", "--verify", "--quiet", `${baseRef}^{commit}`], { cwd: repoRoot, env: gitEnv });
    if (!verify.ok) {
      return {
        ok: false,
        reason: `git base ref ${JSON.stringify(baseRef)} is unavailable (refusing silent fallback to HEAD~1)`,
        files: [],
      };
    }
    if (!headState.hasHead) {
      return {
        ok: false,
        reason: `cannot compare --base ${JSON.stringify(baseRef)} against an unborn git HEAD in ${JSON.stringify(repoRoot)}`,
        files: [],
      };
    }
    const committed = runCmd("git", ["diff", "--name-only", "-z", `${baseRef}...HEAD`], { cwd: repoRoot, env: gitEnv });
    if (!committed.ok) {
      return {
        ok: false,
        reason: `git diff against ${JSON.stringify(baseRef)} failed: ${summarizeStderr(committed)}`,
        files: [],
      };
    }
    for (const p of committed.stdout.split("\0").filter(Boolean)) files.add(p);
  }
  const workingTreeCmds = [
    ["diff", "--name-only", "-z"],
    ["diff", "--cached", "--name-only", "-z"],
    ["ls-files", "--others", "--exclude-standard", "-z"],
  ];
  if (headState.hasHead) {
    workingTreeCmds.unshift(["diff", "--name-only", "-z", "HEAD"]);
  }
  for (const args of workingTreeCmds) {
    const r = runCmd("git", args, { cwd: repoRoot, env: gitEnv });
    if (!r.ok) {
      return {
        ok: false,
        reason: `git ${args[0]} discovery failed: ${summarizeStderr(r)}`,
        files: [],
      };
    }
    for (const p of r.stdout.split("\0").filter(Boolean)) files.add(p);
  }
  if (!files.has("t3code") && headState.hasHead && existsSync(join(repoRoot, "t3code"))) {
    const outerHeadT3 = resolveOuterT3Gitlink(repoRoot, "HEAD", { env: gitEnv });
    if (outerHeadT3.ok && outerHeadT3.sha) {
      const innerT3 = collectT3SubmoduleChangedFiles(repoRoot, { baseRef, env: gitEnv });
      if (innerT3.files.length > 0) {
        files.add("t3code");
      }
    }
  }
  return { ok: true, files: [...files].sort() };
}

function isT3codePath(filePath) {
  return filePath === "t3code" || filePath.startsWith("t3code/");
}

function hasPathUnder(filePath, prefix) {
  return filePath === prefix || filePath.startsWith(`${prefix}/`);
}

function existingRepoPaths(repoRoot, paths) {
  return [...new Set(paths)].filter((filePath) => existsSync(join(repoRoot, filePath)));
}

function existingGoPackageDir(repoRoot, dirPath) {
  const absoluteDir = join(repoRoot, dirPath);
  if (!existsSync(absoluteDir)) return false;
  try {
    return readdirSync(absoluteDir, { withFileTypes: true }).some(
      (entry) => entry.isFile() && entry.name.endsWith(".go"),
    );
  } catch {
    return false;
  }
}

function packageImportPath(dirPath) {
  if (dirPath === "server") return ".";
  return `./${dirPath.slice("server/".length)}`;
}

function collectChangedGoPackages(repoRoot, changedFiles) {
  const packages = new Set();
  for (const filePath of changedFiles) {
    if (!filePath.startsWith("server/") || !filePath.endsWith(".go") || hasPathUnder(filePath, "server/test")) {
      continue;
    }
    const dirPath = dirname(filePath);
    if (existingGoPackageDir(repoRoot, dirPath)) {
      packages.add(packageImportPath(dirPath));
    }
  }
  if (
    changedFiles.includes("server/go.mod") ||
    changedFiles.includes("server/go.sum") ||
    changedFiles.includes("server/.golangci.yml")
  ) {
    if (existingGoPackageDir(repoRoot, "server")) {
      packages.add(".");
    }
  }
  if (changedFiles.some((filePath) => hasPathUnder(filePath, "server/internal/i18n"))) {
    if (existingGoPackageDir(repoRoot, "server/internal/i18n")) {
      packages.add("./internal/i18n");
    }
  }
  if (
    changedFiles.includes("server/api/openapi.yaml") ||
    changedFiles.some((filePath) => hasPathUnder(filePath, "server/internal/i18n"))
  ) {
    packages.add("./internal/pkg/errs");
  }
  if (
    changedFiles.some((filePath) => hasPathUnder(filePath, ".agents/skills/opengent-harness")) &&
    existingGoPackageDir(repoRoot, "server/internal/capability/skillscan")
  ) {
    packages.add("./internal/capability/skillscan");
  }
  return [...packages].sort();
}

const SERVER_MOD_PREFIX = "github.com/opengent7/opengent/server/";
const CMD_WIRING_EXEMPT_MARKER = "harness:cmd-wiring-exempt";

// Test-only and fault-injection helper packages that have non-_test.go files
// (imported by *_test.go suites) and are intentionally excluded from server/cmd/* binaries.
export const CMD_WIRING_EXEMPT_PACKAGES = Object.freeze(
  new Set([
    "internal/modelgateway/connector/cliproxyapi/cliproxyapitest",
    "internal/modelgateway/connector/conntest",
    "internal/modelgateway/connector/litellm/litellmtest",
    "internal/modelgateway/connector/newapi/newapitest",
    "internal/modelgateway/connector/realupstreamtest",
    "internal/modelgateway/connector/sub2api/sub2apitest",
    "internal/pkg/clock/clocktest",
    "internal/pkg/proptest",
    "internal/provider/faulty",
    "internal/provider/providertest",
    "internal/provider/providertest/egressprobe",
    "internal/provider/sandbox/daytona/daytonatest",
    "internal/provider/sandbox/e2bwire/e2bwiretest",
    "internal/provider/sandbox/sandboxtest",
    "internal/provider/sandbox/vercel/verceltest",
  ]),
);

const GO_KNOWN_GOOS = new Set([
  "aix",
  "android",
  "darwin",
  "dragonfly",
  "freebsd",
  "hurd",
  "illumos",
  "ios",
  "js",
  "linux",
  "nacl",
  "netbsd",
  "openbsd",
  "plan9",
  "solaris",
  "unix",
  "wasip1",
  "windows",
  "zos",
]);

const GO_KNOWN_GOARCH = new Set([
  "386",
  "amd64",
  "amd64p32",
  "arm",
  "arm64",
  "arm64be",
  "armbe",
  "loong64",
  "mips",
  "mips64",
  "mips64le",
  "mips64p32",
  "mips64p32le",
  "mipsle",
  "ppc",
  "ppc64",
  "ppc64le",
  "riscv",
  "riscv64",
  "s390",
  "s390x",
  "sparc",
  "sparc64",
  "wasm",
]);

export function evaluateGoBuildExpr(expr, isTagActive) {
  const tokens = [];
  let idx = 0;
  while (idx < expr.length) {
    const ch = expr[idx];
    if (/\s/.test(ch)) {
      idx++;
      continue;
    }
    if (ch === "(" || ch === ")" || ch === "!") {
      tokens.push(ch);
      idx++;
      continue;
    }
    if (expr.startsWith("&&", idx) || expr.startsWith("||", idx)) {
      tokens.push(expr.slice(idx, idx + 2));
      idx += 2;
      continue;
    }
    const identMatch = expr.slice(idx).match(/^[A-Za-z0-9_.]+/);
    if (!identMatch) {
      return false;
    }
    tokens.push(identMatch[0]);
    idx += identMatch[0].length;
  }
  if (tokens.length === 0) return false;

  let pos = 0;
  const parseOr = () => {
    let left = parseAnd();
    if (left === null) return null;
    while (tokens[pos] === "||") {
      pos++;
      const right = parseAnd();
      if (right === null) return null;
      left = left || right;
    }
    return left;
  };
  const parseAnd = () => {
    let left = parseUnary();
    if (left === null) return null;
    while (tokens[pos] === "&&") {
      pos++;
      const right = parseUnary();
      if (right === null) return null;
      left = left && right;
    }
    return left;
  };
  const parseUnary = () => {
    if (tokens[pos] === "!") {
      pos++;
      const operand = parseUnary();
      return operand === null ? null : !operand;
    }
    if (tokens[pos] === "(") {
      pos++;
      const inner = parseOr();
      if (inner === null || tokens[pos] !== ")") return null;
      pos++;
      return inner;
    }
    const tok = tokens[pos];
    if (!tok || tok === ")" || tok === "&&" || tok === "||") return null;
    pos++;
    return Boolean(isTagActive(tok));
  };

  const result = parseOr();
  if (result === null || pos !== tokens.length) return false;
  return result;
}

function detectMaxGoMinorVersion(serverDir) {
  let maxMinor = 27;
  try {
    const raw = readFileSync(join(serverDir, "go.mod"), "utf8");
    for (const match of raw.matchAll(/^(?:go|toolchain\s+go)\s*1\.(\d+)/gm)) {
      const minor = Number(match[1]);
      if (Number.isFinite(minor) && minor > maxMinor) {
        maxMinor = minor;
      }
    }
  } catch {
    // Default to 27 when server/go.mod is absent in synthetic test fixtures.
  }
  return maxMinor;
}

function isProdLinuxTagActive(arch, tag, maxGoMinor = 27) {
  if (tag === "linux" || tag === "unix" || tag === "gc" || tag === arch) return true;
  const goVer = tag.match(/^go1\.(\d+)$/);
  if (goVer) {
    const minor = Number(goVer[1]);
    return minor >= 1 && minor <= maxGoMinor;
  }
  return false;
}

function matchesGoFilenameConstraintsForLinuxProd(fileName) {
  if (!fileName.endsWith(".go") || fileName.endsWith("_test.go")) return false;
  const stem = fileName.slice(0, -".go".length);
  const parts = stem.split("_");
  if (parts.length < 2) return true;
  const last = parts[parts.length - 1];
  const prev = parts[parts.length - 2];
  if (parts.length >= 3 && GO_KNOWN_GOOS.has(prev) && GO_KNOWN_GOARCH.has(last)) {
    return (prev === "linux" || prev === "unix") && (last === "amd64" || last === "arm64");
  }
  if (GO_KNOWN_GOOS.has(last)) {
    return last === "linux" || last === "unix";
  }
  if (GO_KNOWN_GOARCH.has(last)) {
    return last === "amd64" || last === "arm64";
  }
  return true;
}

function extractHeaderBeforePackage(sourceText) {
  const tokenRe = /\/\/[^\n]*|\/\*[\s\S]*?\*\/|`[\s\S]*?`|"(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*'|\bpackage\b/g;
  for (const match of sourceText.matchAll(tokenRe)) {
    if (match[0] === "package") {
      return sourceText.slice(0, match.index);
    }
  }
  return sourceText;
}

function isIgnoredNonLinuxProdGoFile(fileName, sourceText, maxGoMinor = 27) {
  if (!matchesGoFilenameConstraintsForLinuxProd(fileName)) {
    return true;
  }
  const header = extractHeaderBeforePackage(sourceText);
  const goBuildExprs = [];
  for (const rawLine of header.split("\n")) {
    const trimmed = rawLine.trim();
    if (trimmed.startsWith("//go:build")) {
      goBuildExprs.push(trimmed.slice("//go:build".length).trim());
    }
  }
  if (goBuildExprs.length === 0) {
    return false;
  }
  // Multiple //go:build lines are invalid Go syntax rejected by go build; ignore such files when collecting
  // cmd/* -> internal/* wiring edges so an unbuildable file in cmd/* cannot mask an unwired package.
  if (goBuildExprs.length > 1) {
    return true;
  }
  const expr = goBuildExprs[0];
  const activeOnAmd64 = evaluateGoBuildExpr(expr, (tag) => isProdLinuxTagActive("amd64", tag, maxGoMinor));
  const activeOnArm64 = evaluateGoBuildExpr(expr, (tag) => isProdLinuxTagActive("arm64", tag, maxGoMinor));
  return !(activeOnAmd64 || activeOnArm64);
}

function unquoteGoImportLiteral(token) {
  if (token.startsWith("`") && token.endsWith("`")) {
    return token.slice(1, -1);
  }
  if (token.startsWith('"') && token.endsWith('"')) {
    try {
      return JSON.parse(token);
    } catch {
      return token.slice(1, -1);
    }
  }
  return "";
}

function parseGoInternalImports(sourceText) {
  const imports = new Set();
  const tokenRe = /\/\/[^\n]*|\/\*[\s\S]*?\*\/|`[\s\S]*?`|"(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*'|[()]|[A-Za-z_][A-Za-z0-9_]*|\./g;
  let state = "before_package";
  for (const match of sourceText.matchAll(tokenRe)) {
    const tok = match[0];
    if (tok.startsWith("//") || tok.startsWith("/*") || tok.startsWith("'")) continue;
    if (state === "before_package") {
      if (tok === "package") state = "package_name";
      continue;
    }
    if (state === "package_name") {
      state = "top";
      continue;
    }
    if (state === "top") {
      if (tok === "import") {
        state = "import_head";
        continue;
      }
      if (tok === "func" || tok === "type" || tok === "var" || tok === "const") {
        break;
      }
      continue;
    }
    if (state === "import_head") {
      if (tok === "(") {
        state = "import_group";
        continue;
      }
      if (tok.startsWith('"') || tok.startsWith("`")) {
        const imp = unquoteGoImportLiteral(tok);
        if (imp.startsWith(SERVER_MOD_PREFIX)) imports.add(imp.slice(SERVER_MOD_PREFIX.length));
        state = "top";
      }
      continue;
    }
    if (state === "import_group") {
      if (tok === ")") {
        state = "top";
        continue;
      }
      if (tok.startsWith('"') || tok.startsWith("`")) {
        const imp = unquoteGoImportLiteral(tok);
        if (imp.startsWith(SERVER_MOD_PREFIX)) imports.add(imp.slice(SERVER_MOD_PREFIX.length));
      }
    }
  }
  return imports;
}

function hasCmdWiringExemptDirective(sourceText) {
  const header = extractHeaderBeforePackage(sourceText);
  return header.split("\n").some((line) => {
    const trimmed = line.trim();
    return trimmed.startsWith("//") && trimmed.includes(CMD_WIRING_EXEMPT_MARKER);
  });
}

function isExemptFromCmdWiring(pkgRel, explicitMarkerPackages) {
  if (pkgRel === "internal/tools" || pkgRel.startsWith("internal/tools/")) return true;
  if (CMD_WIRING_EXEMPT_PACKAGES.has(pkgRel)) return true;
  return explicitMarkerPackages.has(pkgRel);
}

export function analyzeGoCommandWiring(repoRoot) {
  const serverDir = join(repoRoot, "server");
  const cmdRoot = join(serverDir, "cmd");
  const internalRoot = join(serverDir, "internal");
  if (!existsSync(cmdRoot) || !existsSync(internalRoot)) {
    return {
      available: false,
      commands: [],
      totalInternalPackages: 0,
      unwiredPackages: [],
      packageToCommands: {},
    };
  }

  const prodPackages = new Set();
  const pkgImports = new Map();
  const explicitExemptPackages = new Set();
  const maxGoMinor = detectMaxGoMinorVersion(serverDir);

  const walkServerSubtree = (absDir) => {
    let entries;
    try {
      entries = readdirSync(absDir, { withFileTypes: true });
    } catch {
      return;
    }
    const relDir = relative(serverDir, absDir).replaceAll("\\", "/");
    for (const entry of entries) {
      if (entry.isDirectory()) {
        if (entry.name.startsWith(".") || entry.name === "testdata") continue;
        walkServerSubtree(join(absDir, entry.name));
        continue;
      }
      if (!entry.isFile()) continue;
      if (!matchesGoFilenameConstraintsForLinuxProd(entry.name)) continue;
      let raw;
      try {
        raw = readFileSync(join(absDir, entry.name), "utf8");
      } catch {
        continue;
      }
      if (isIgnoredNonLinuxProdGoFile(entry.name, raw, maxGoMinor)) continue;
      prodPackages.add(relDir);
      if (hasCmdWiringExemptDirective(raw)) {
        explicitExemptPackages.add(relDir);
      }
      let deps = pkgImports.get(relDir);
      if (!deps) {
        deps = new Set();
        pkgImports.set(relDir, deps);
      }
      for (const dep of parseGoInternalImports(raw)) {
        deps.add(dep);
      }
    }
  };

  walkServerSubtree(cmdRoot);
  walkServerSubtree(internalRoot);

  const commands = [...prodPackages]
    .filter((pkg) => /^cmd\/[^/]+$/.test(pkg))
    .map((pkg) => pkg.slice("cmd/".length))
    .sort();

  const reachable = new Set();
  const pkgCmdMap = new Map();
  for (const cmdName of commands) {
    const visited = new Set();
    const stack = [`cmd/${cmdName}`];
    while (stack.length > 0) {
      const current = stack.pop();
      if (visited.has(current)) continue;
      visited.add(current);
      reachable.add(current);
      if (current.startsWith("internal/")) {
        let list = pkgCmdMap.get(current);
        if (!list) {
          list = [];
          pkgCmdMap.set(current, list);
        }
        list.push(cmdName);
      }
      const deps = pkgImports.get(current);
      if (deps) {
        for (const dep of deps) {
          if (!visited.has(dep)) stack.push(dep);
        }
      }
    }
  }

  const candidateInternal = [...prodPackages]
    .filter((pkg) => pkg.startsWith("internal/") && !isExemptFromCmdWiring(pkg, explicitExemptPackages))
    .sort();
  const unwiredPackages = candidateInternal.filter((pkg) => !reachable.has(pkg));
  const packageToCommands = {};
  for (const pkg of [...pkgCmdMap.keys()].sort()) {
    packageToCommands[pkg] = pkgCmdMap.get(pkg).sort();
  }

  return {
    available: true,
    commands,
    totalInternalPackages: candidateInternal.length,
    unwiredPackages,
    packageToCommands,
  };
}

function evaluateGoCmdWiring(repoRoot) {
  const started = Date.now();
  const wiring = analyzeGoCommandWiring(repoRoot);
  if (!wiring.available) {
    return {
      status: "NOT RUN",
      durationMs: Date.now() - started,
      reason: "server/cmd or server/internal directory not present",
    };
  }
  if (wiring.unwiredPackages.length > 0) {
    return {
      status: "FAIL",
      durationMs: Date.now() - started,
      reason: `unwired production server/internal package(s) unreachable from server/cmd/*: ${wiring.unwiredPackages.join(", ")} (wire into server/cmd/*, or mark intentional test-only helpers via '// ${CMD_WIRING_EXEMPT_MARKER}' / CMD_WIRING_EXEMPT_PACKAGES)`,
    };
  }
  return {
    status: "PASS",
    durationMs: Date.now() - started,
    reason: `${wiring.totalInternalPackages} production server/internal package(s) wired across ${wiring.commands.length} server/cmd/* binaries`,
  };
}

function buildGoCmdWiringCheck() {
  return plannedCheck(
    {
      id: "go-cmd-wiring-parity",
      layer: "L2",
      command: "verify every production server/internal/* package is reachable from server/cmd/*",
      reason: "prevent orphaned subsystems declared complete before production cmd/server or cmd/gateway wiring",
    },
    (root) => evaluateGoCmdWiring(root),
  );
}

function emptyPublishImpact() {
  return {
    available: false,
    platformTargets: [],
    needRuntime: false,
    needT3Artifact: false,
    needCharts: false,
    needSdkSync: false,
    needApiCompat: false,
    hasAnyImage: false,
    reasons: {},
  };
}

function parsePublishImpactJson(rawStdout) {
  const parsed = JSON.parse(rawStdout);
  return {
    available: true,
    platformTargets: Array.isArray(parsed.platform_targets) ? parsed.platform_targets : [],
    needRuntime: Boolean(parsed.need_runtime),
    needT3Artifact: Boolean(parsed.need_t3_artifact),
    needCharts: Boolean(parsed.need_charts),
    needSdkSync: Boolean(parsed.need_sdk_sync),
    needApiCompat: Boolean(parsed.need_api_compat),
    hasAnyImage: Boolean(parsed.has_any_image),
    reasons: parsed.reasons && typeof parsed.reasons === "object" ? parsed.reasons : {},
  };
}

export function computePublishImpact(repoRoot, changedFiles, { env = process.env } = {}) {
  if (!Array.isArray(changedFiles) || changedFiles.length === 0) return emptyPublishImpact();
  const detectScript = join(repoRoot, "scripts/detect-publish-targets.sh");
  if (!existsSync(detectScript) || !commandExists("bash", env) || !commandExists("python3", env)) {
    return emptyPublishImpact();
  }
  const tempDir = mkdtempSync(join(tmpdir(), "harness-publish-impact-"));
  try {
    const filesPath = join(tempDir, "changed-files.txt");
    writeFileSync(filesPath, `${changedFiles.join("\n")}\n`, { encoding: "utf8", mode: 0o600 });
    const res = runCmd("bash", [detectScript, "--files-file", filesPath, "--format", "json"], { cwd: repoRoot, env });
    if (!res.ok) return emptyPublishImpact();
    return parsePublishImpactJson(res.stdout);
  } catch {
    return emptyPublishImpact();
  } finally {
    rmSync(tempDir, { recursive: true, force: true });
  }
}

async function computePublishImpactAsync(repoRoot, changedFiles, { env = process.env } = {}) {
  if (!Array.isArray(changedFiles) || changedFiles.length === 0) return emptyPublishImpact();
  const detectScript = join(repoRoot, "scripts/detect-publish-targets.sh");
  if (!existsSync(detectScript) || !commandExists("bash", env) || !commandExists("python3", env)) {
    return emptyPublishImpact();
  }
  const tempDir = mkdtempSync(join(tmpdir(), "harness-publish-impact-"));
  try {
    const filesPath = join(tempDir, "changed-files.txt");
    writeFileSync(filesPath, `${changedFiles.join("\n")}\n`, { encoding: "utf8", mode: 0o600 });
    const res = await runCmdAsync("bash", [detectScript, "--files-file", filesPath, "--format", "json"], {
      cwd: repoRoot,
      env,
    });
    if (!res.ok) return emptyPublishImpact();
    return parsePublishImpactJson(res.stdout);
  } catch {
    return emptyPublishImpact();
  } finally {
    rmSync(tempDir, { recursive: true, force: true });
  }
}

function formatPublishImpactSummary(publishImpact) {
  if (!publishImpact?.available) return null;
  const platform = publishImpact.platformTargets.length > 0 ? publishImpact.platformTargets.join(", ") : "none";
  return `Affected deploy targets: platform=[${platform}], runtime=${publishImpact.needRuntime ? "yes" : "no"}, t3-artifact=${publishImpact.needT3Artifact ? "yes" : "no"}, charts=${publishImpact.needCharts ? "yes" : "no"}`;
}

function hasDeletedGoSourcePackage(repoRoot, changedFiles) {
  for (const filePath of changedFiles) {
    if (!filePath.startsWith("server/") || !filePath.endsWith(".go") || hasPathUnder(filePath, "server/test")) {
      continue;
    }
    const dirPath = dirname(filePath);
    if (!existingGoPackageDir(repoRoot, dirPath)) {
      return true;
    }
  }
  return false;
}

function collectScriptTestFiles(repoRoot, changedFiles) {
  const scriptChanges = changedFiles.filter((filePath) => hasPathUnder(filePath, "scripts"));
  if (scriptChanges.length === 0) return [];
  const directOrColocated = [];
  for (const filePath of scriptChanges) {
    if (/\.test\.m?js$/.test(filePath)) {
      directOrColocated.push(filePath);
      continue;
    }
    const stem = filePath.replace(/\.(mjs|cjs|js|sh)$/, "");
    if (stem !== filePath) {
      directOrColocated.push(`${stem}.test.mjs`, `${stem}.test.js`);
    }
  }
  const matched = existingRepoPaths(repoRoot, directOrColocated).sort();
  if (matched.length > 0) return matched;
  return walkFiles(join(repoRoot, "scripts"), (_, name) => /\.test\.m?js$/.test(name))
    .map((fullPath) => relative(repoRoot, fullPath))
    .sort();
}

function isMigrationPath(filePath) {
  return hasPathUnder(filePath, "server/internal/store/migrations") || filePath === "server/internal/store/migrations.sum";
}

function isDocumentationPath(filePath) {
  return (
    hasPathUnder(filePath, "docs") ||
    hasPathUnder(filePath, ".agents/skills") ||
    hasPathUnder(filePath, ".claude/skills") ||
    filePath === "AGENTS.md" ||
    filePath.endsWith("/AGENTS.md") ||
    filePath === "README.md" ||
    filePath.endsWith("/README.md") ||
    hasPathUnder(filePath, "server/internal/doccontract")
  );
}

function isFactoryPath(filePath) {
  return (
    hasPathUnder(filePath, ".factory") ||
    filePath === "Makefile" ||
    filePath === "AGENTS.md" ||
    filePath.endsWith("/AGENTS.md") ||
    hasPathUnder(filePath, "server/internal/tools/factoryctl")
  );
}

function isGoChangePath(filePath) {
  return (
    (filePath.startsWith("server/") && filePath.endsWith(".go")) ||
    filePath === "server/go.mod" ||
    filePath === "server/go.sum" ||
    filePath === "server/.golangci.yml" ||
    filePath === "server/api/openapi.yaml" ||
    hasPathUnder(filePath, "server/internal/i18n") ||
    hasPathUnder(filePath, ".agents/skills/opengent-harness")
  );
}

function isOpenApiSdkPath(filePath) {
  return filePath === "server/api/openapi.yaml" || hasPathUnder(filePath, "sdk/go") || hasPathUnder(filePath, "server/internal/tools/gensdk");
}

function isAdminWebPath(filePath) {
  return hasPathUnder(filePath, "admin-web");
}

function isRepoRootGuardPath(filePath) {
  return (
    hasPathUnder(filePath, ".github/workflows") ||
    filePath === "Makefile" ||
    hasPathUnder(filePath, "scripts") ||
    /^server\/[^/]+_test\.go$/.test(filePath)
  );
}

function isAdminScriptPath(filePath) {
  return /\.(ts|tsx|js|mjs|cjs)$/.test(filePath) && /^(src|e2e|e2e-live)\//.test(filePath);
}

function isAdminFormatPath(filePath) {
  if (!/\.(ts|tsx|js|mjs|cjs|json|css)$/.test(filePath)) return false;
  if (filePath === "routeTree.gen.ts" || filePath.endsWith("/routeTree.gen.ts")) return false;
  return !hasPathUnder(filePath, "dist") && !hasPathUnder(filePath, "node_modules");
}

function isAdminTestPath(filePath) {
  return /^src\/.*\.(test|prop\.test)\.(ts|tsx)$/.test(filePath);
}

function adminWebRelativePath(filePath) {
  return filePath.slice("admin-web/".length);
}

function collectAdminWebTestFiles(repoRoot, changedFiles) {
  const adminChangedFiles = changedFiles.filter(isAdminWebPath);
  const guardFiles = [
    "admin-web/src/conventions.test.ts",
    "admin-web/src/api/queryKeys.test.ts",
    "admin-web/src/features/audit/auditLabels.test.ts",
    "admin-web/src/i18n/noLiteralText.test.ts",
  ];
  const changedTests = adminChangedFiles
    .filter((filePath) => isAdminTestPath(adminWebRelativePath(filePath)))
    .filter((filePath) => existsSync(join(repoRoot, filePath)));
  const colocatedTests = [];
  for (const filePath of adminChangedFiles) {
    const relativePath = adminWebRelativePath(filePath);
    if (!relativePath.startsWith("src/") || !/\.(ts|tsx)$/.test(relativePath) || isAdminTestPath(relativePath)) {
      continue;
    }
    const stem = relativePath.replace(/\.(ts|tsx)$/, "");
    const candidates = [
      `${stem}.test.ts`,
      `${stem}.test.tsx`,
      `${stem}.prop.test.ts`,
      `${stem}.prop.test.tsx`,
    ].map((candidate) => `admin-web/${candidate}`);
    colocatedTests.push(...candidates);
  }
  return existingRepoPaths(repoRoot, [...guardFiles, ...changedTests, ...colocatedTests]).map(adminWebRelativePath);
}

function commandText(command, args = []) {
  const renderedArgs = args.map((arg) => {
    if (/^[A-Za-z0-9_./=-]+$/.test(arg)) return arg;
    return `'${String(arg).replaceAll("'", "'\\''")}'`;
  });
  return [command, ...renderedArgs].join(" ");
}

function plannedCheck(fields, runner, asyncRunner = null) {
  const check = { ...fields };
  Object.defineProperty(check, "runner", { value: runner, enumerable: false });
  if (asyncRunner) {
    Object.defineProperty(check, "asyncRunner", { value: asyncRunner, enumerable: false });
  }
  return check;
}

function plannedSingleCmdCheck(fields, { cmd, args, cwd, requireGo = false, transformEnv = null, passReason }) {
  const format = (result) => ({
    status: result.ok ? "PASS" : result.notFound ? "BLOCKED" : "FAIL",
    durationMs: result.durationMs,
    reason: result.ok ? passReason : summarizeStderr(result),
  });
  const resolveOpts = (root, env) => ({
    cwd: typeof cwd === "function" ? cwd(root) : root,
    env: transformEnv ? transformEnv(env) : env,
  });
  return plannedCheck(
    fields,
    (root, { env = process.env } = {}) => {
      if (requireGo && !commandExists("go", env)) return goBlockedResult();
      return format(runCmd(cmd, args, resolveOpts(root, env)));
    },
    async (root, { env = process.env, runLimited = (fn) => fn() } = {}) => {
      if (requireGo && !commandExists("go", env)) return goBlockedResult();
      return format(await runLimited(() => runCmdAsync(cmd, args, resolveOpts(root, env))));
    },
  );
}

function runCommandSequence(repoRoot, commands, { env = process.env } = {}) {
  const started = Date.now();
  let firstFailure = null;
  for (const command of commands) {
    const result = runCmd(command.command, command.args, { cwd: command.cwd || repoRoot, env });
    if (!result.ok && !firstFailure) {
      firstFailure = {
        status: result.notFound ? "BLOCKED" : "FAIL",
        reason: `${commandText(command.displayCommand || command.command, command.displayArgs || command.args)} failed: ${summarizeStderr(result)}`,
      };
    }
  }
  return {
    status: firstFailure?.status || "PASS",
    durationMs: Date.now() - started,
    reason: firstFailure?.reason || "all planned commands passed",
  };
}

async function runCommandSequenceAsync(repoRoot, commands, { env = process.env, runLimited = (fn) => fn() } = {}) {
  const started = Date.now();
  let firstFailure = null;
  for (const command of commands) {
    const result = await runLimited(() => runCmdAsync(command.command, command.args, { cwd: command.cwd || repoRoot, env }));
    if (!result.ok && !firstFailure) {
      firstFailure = {
        status: result.notFound ? "BLOCKED" : "FAIL",
        reason: `${commandText(command.displayCommand || command.command, command.displayArgs || command.args)} failed: ${summarizeStderr(result)}`,
      };
    }
  }
  return {
    status: firstFailure?.status || "PASS",
    durationMs: Date.now() - started,
    reason: firstFailure?.reason || "all planned commands passed",
  };
}

async function runCommandsParallelAsync(repoRoot, commands, { env = process.env, runLimited = (fn) => fn() } = {}) {
  const started = Date.now();
  if (commands.length <= 1) {
    return runCommandSequenceAsync(repoRoot, commands, { env, runLimited });
  }
  const results = new Array(commands.length);
  const grouped = new Map();
  const tasks = [];
  for (let i = 0; i < commands.length; i++) {
    const command = commands[i];
    if (command.serialGroup) {
      if (!grouped.has(command.serialGroup)) {
        grouped.set(command.serialGroup, []);
      }
      grouped.get(command.serialGroup).push({ index: i, command });
    } else {
      tasks.push(
        (async () => {
          results[i] = await runLimited(() =>
            runCmdAsync(command.command, command.args, { cwd: command.cwd || repoRoot, env }),
          );
        })(),
      );
    }
  }
  for (const chain of grouped.values()) {
    tasks.push(
      (async () => {
        for (const { index, command } of chain) {
          results[index] = await runLimited(() =>
            runCmdAsync(command.command, command.args, { cwd: command.cwd || repoRoot, env }),
          );
        }
      })(),
    );
  }
  await Promise.all(tasks);
  let firstFailure = null;
  for (let i = 0; i < commands.length; i++) {
    const result = results[i];
    const command = commands[i];
    if (!result.ok && !firstFailure) {
      firstFailure = {
        status: result.notFound ? "BLOCKED" : "FAIL",
        reason: `${commandText(command.displayCommand || command.command, command.displayArgs || command.args)} failed: ${summarizeStderr(result)}`,
      };
    }
  }
  return {
    status: firstFailure?.status || "PASS",
    durationMs: Date.now() - started,
    reason: firstFailure?.reason || "all planned commands passed",
  };
}

function goBlockedResult() {
  return { status: "BLOCKED", durationMs: 0, reason: "go toolchain not found in PATH" };
}

function buildGoChangedPackagesCheck(repoRoot, changedFiles) {
  const unitPackages = collectChangedGoPackages(repoRoot, changedFiles).filter((pkg) => pkg !== "./test");
  const deletedUnitPackage = hasDeletedGoSourcePackage(repoRoot, changedFiles);
  const integrationChanged =
    changedFiles.some((filePath) => hasPathUnder(filePath, "server/test")) &&
    existingGoPackageDir(repoRoot, "server/test");
  const commands = [];
  const subcommandsDisplay = [];
  const lintConcurrencyFlag = `--concurrency=${DEFAULT_GOLANGCI_LINT_CONCURRENCY}`;
  if (unitPackages.length > 0) {
    commands.push({
      command: "go",
      args: ["tool", "golangci-lint", "run", lintConcurrencyFlag, ...unitPackages],
      cwd: join(repoRoot, "server"),
      displayCommand: `cd server && go tool golangci-lint run ${lintConcurrencyFlag}`,
      displayArgs: unitPackages,
      serialGroup: "golangci-lint",
    });
    subcommandsDisplay.push(commandText(`go tool golangci-lint run ${lintConcurrencyFlag}`, unitPackages));
    commands.push({
      command: "go",
      args: ["test", "-short", ...unitPackages],
      cwd: join(repoRoot, "server"),
      displayCommand: "cd server && go test -short",
      displayArgs: unitPackages,
    });
    subcommandsDisplay.push(commandText("go test -short", unitPackages));
  }
  if (deletedUnitPackage) {
    commands.push({
      command: "go",
      args: ["build", "./..."],
      cwd: join(repoRoot, "server"),
      displayCommand: "cd server && go build ./...",
      displayArgs: [],
    });
    subcommandsDisplay.push("go build ./...");
  }
  if (integrationChanged) {
    commands.push({
      command: "go",
      args: ["tool", "golangci-lint", "run", lintConcurrencyFlag, "--build-tags=integration", "./test"],
      cwd: join(repoRoot, "server"),
      displayCommand: `cd server && go tool golangci-lint run ${lintConcurrencyFlag} --build-tags=integration ./test`,
      displayArgs: [],
      serialGroup: "golangci-lint",
    });
    subcommandsDisplay.push(`go tool golangci-lint run ${lintConcurrencyFlag} --build-tags=integration ./test`);
    commands.push({
      command: "go",
      args: ["test", "-tags=integration", "-c", "-o", devNull, "./test"],
      cwd: join(repoRoot, "server"),
      displayCommand: `cd server && go test -tags=integration -c -o ${devNull} ./test`,
      displayArgs: [],
    });
    subcommandsDisplay.push(`go test -tags=integration -c -o ${devNull} ./test`);
  }
  const command = subcommandsDisplay.length
    ? `cd server && ${subcommandsDisplay.join(" && ")}`
    : "no changed Go package directories with existing .go files";
  return plannedCheck(
    {
      id: "go-changed-packages",
      layer: "L2/L3",
      command,
      reason:
        commands.length > 0
          ? `changed unit packages: ${unitPackages.join(", ") || "<none>"}; deletedPkg=${deletedUnitPackage}; integration=${integrationChanged}`
          : "Go-related files changed without an existing package directory to test",
    },
    (root, { env = process.env } = {}) => {
      if (!commands.length) return { status: "NOT RUN", durationMs: 0, reason: "no existing changed Go package directories to test" };
      if (!commandExists("go", env)) return goBlockedResult();
      return runCommandSequence(root, commands, { env });
    },
    async (root, { env = process.env, runLimited } = {}) => {
      if (!commands.length) return { status: "NOT RUN", durationMs: 0, reason: "no existing changed Go package directories to test" };
      if (!commandExists("go", env)) return goBlockedResult();
      return runCommandsParallelAsync(root, commands, { env, runLimited });
    },
  );
}

function resolveAdminWebLocalBin(root, binName, env) {
  if (process.platform === "win32" || !commandExists("node", env)) {
    return null;
  }
  const candidate = join(root, "admin-web/node_modules/.bin", binName);
  return isExecutableFile(candidate) ? candidate : null;
}

function buildAdminWebPreflightCheck(repoRoot, changedFiles) {
  const changedAdminFiles = changedFiles
    .filter(isAdminWebPath)
    .map(adminWebRelativePath);
  const existingAdminFiles = changedAdminFiles.filter((filePath) => existsSync(join(repoRoot, "admin-web", filePath)));
  const lintFiles = existingAdminFiles.filter(isAdminScriptPath);
  const formatFiles = existingAdminFiles.filter(isAdminFormatPath);
  const testFiles = collectAdminWebTestFiles(repoRoot, changedFiles);
  const buildCommands = (root, env) => {
    const adminDir = join(root, "admin-web");
    const tscBin = resolveAdminWebLocalBin(root, "tsc", env);
    const vpBin = resolveAdminWebLocalBin(root, "vp", env);
    const cmds = [
      tscBin
        ? {
            command: tscBin,
            args: ["--noEmit"],
            cwd: adminDir,
            displayCommand: "pnpm -C admin-web typecheck",
            displayArgs: [],
          }
        : {
            command: "pnpm",
            args: ["-C", "admin-web", "typecheck"],
            displayCommand: "pnpm -C admin-web typecheck",
            displayArgs: [],
          },
      {
        command: process.execPath,
        args: ["admin-web/scripts/check-i18n.mjs"],
        displayCommand: "node admin-web/scripts/check-i18n.mjs",
        displayArgs: [],
      },
    ];
    if (lintFiles.length > 0) {
      cmds.push(
        vpBin
          ? {
              command: vpBin,
              args: ["lint", ...lintFiles],
              cwd: adminDir,
              displayCommand: "pnpm -C admin-web exec vp lint",
              displayArgs: lintFiles,
            }
          : {
              command: "pnpm",
              args: ["-C", "admin-web", "exec", "vp", "lint", ...lintFiles],
              displayCommand: "pnpm -C admin-web exec vp lint",
              displayArgs: lintFiles,
            },
      );
    }
    if (formatFiles.length > 0) {
      cmds.push(
        vpBin
          ? {
              command: vpBin,
              args: ["fmt", "--check", ...formatFiles],
              cwd: adminDir,
              displayCommand: "pnpm -C admin-web exec vp fmt --check",
              displayArgs: formatFiles,
            }
          : {
              command: "pnpm",
              args: ["-C", "admin-web", "exec", "vp", "fmt", "--check", ...formatFiles],
              displayCommand: "pnpm -C admin-web exec vp fmt --check",
              displayArgs: formatFiles,
            },
      );
    }
    cmds.push(
      vpBin
        ? {
            command: vpBin,
            args: ["test", "run", "--passWithNoTests", ...testFiles],
            cwd: adminDir,
            displayCommand: "pnpm -C admin-web exec vp test run --passWithNoTests",
            displayArgs: testFiles,
          }
        : {
            command: "pnpm",
            args: ["-C", "admin-web", "exec", "vp", "test", "run", "--passWithNoTests", ...testFiles],
            displayCommand: "pnpm -C admin-web exec vp test run --passWithNoTests",
            displayArgs: testFiles,
          },
    );
    return cmds;
  };
  const displayCommands = buildCommands(repoRoot, process.env);
  return plannedCheck(
    {
      id: "admin-web-preflight",
      layer: "L2/L3",
      command: displayCommands.map((item) => commandText(item.displayCommand, item.displayArgs)).join(" && "),
      reason: `existing changed Admin Web files=${existingAdminFiles.length}, lint=${lintFiles.length}, format=${formatFiles.length}, tests=${testFiles.length}`,
    },
    (root, { env = process.env } = {}) => {
      if (!commandExists("pnpm", env)) return { status: "BLOCKED", durationMs: 0, reason: "pnpm toolchain not found in PATH" };
      return runCommandSequence(root, buildCommands(root, env), { env });
    },
    async (root, { env = process.env, runLimited } = {}) => {
      if (!commandExists("pnpm", env)) return { status: "BLOCKED", durationMs: 0, reason: "pnpm toolchain not found in PATH" };
      return runCommandsParallelAsync(root, buildCommands(root, env), { env, runLimited });
    },
  );
}

function buildAdminWebAuditParityCheck(repoRoot) {
  const hasPureNodeChecker = (root) => existsSync(join(root, "admin-web/scripts/check-audit-labels.mjs"));
  const buildCommands = (root) => {
    const cmds = [
      {
        command: process.execPath,
        args: ["admin-web/scripts/check-i18n.mjs"],
        displayCommand: "node admin-web/scripts/check-i18n.mjs",
        displayArgs: [],
      },
    ];
    if (hasPureNodeChecker(root)) {
      cmds.push({
        command: process.execPath,
        args: ["admin-web/scripts/check-audit-labels.mjs", "--root", root],
        displayCommand: "node admin-web/scripts/check-audit-labels.mjs",
        displayArgs: [],
      });
    } else {
      cmds.push({
        command: "pnpm",
        args: ["-C", "admin-web", "exec", "vp", "test", "run", "--passWithNoTests", "src/features/audit/auditLabels.test.ts"],
        displayCommand: "pnpm -C admin-web exec vp test run --passWithNoTests",
        displayArgs: ["src/features/audit/auditLabels.test.ts"],
      });
    }
    return cmds;
  };
  const planCommands = buildCommands(repoRoot);
  return plannedCheck(
    {
      id: "admin-web-audit-parity",
      layer: "L2/L3",
      command: planCommands.map((item) => commandText(item.displayCommand, item.displayArgs)).join(" && "),
      reason: "server/internal production Go files changed; verify audit.Entry action/resourceType i18n parity before full suite",
    },
    (root, { env = process.env } = {}) => {
      if (hasPureNodeChecker(root)) {
        return runCommandSequence(root, buildCommands(root), { env });
      }
      if (!existsSync(join(root, "admin-web/node_modules"))) {
        return {
          status: "NOT RUN",
          durationMs: 0,
          reason: "admin-web/node_modules not installed; audit label parity deferred to frontend gate",
        };
      }
      if (!commandExists("pnpm", env)) return { status: "BLOCKED", durationMs: 0, reason: "pnpm toolchain not found in PATH" };
      return runCommandSequence(root, buildCommands(root), { env });
    },
    async (root, { env = process.env, runLimited } = {}) => {
      if (hasPureNodeChecker(root)) {
        return runCommandsParallelAsync(root, buildCommands(root), { env, runLimited });
      }
      if (!existsSync(join(root, "admin-web/node_modules"))) {
        return {
          status: "NOT RUN",
          durationMs: 0,
          reason: "admin-web/node_modules not installed; audit label parity deferred to frontend gate",
        };
      }
      if (!commandExists("pnpm", env)) return { status: "BLOCKED", durationMs: 0, reason: "pnpm toolchain not found in PATH" };
      return runCommandsParallelAsync(root, buildCommands(root), { env, runLimited });
    },
  );
}

const COMMENTLINT_SKIP_SEGMENTS = new Set([".git", ".build", "vendor", "node_modules", "testdata"]);

function isCommentLintableGoPath(filePath) {
  if (!(hasPathUnder(filePath, "server") || hasPathUnder(filePath, "sdk/go")) || !filePath.endsWith(".go")) {
    return false;
  }
  if (
    hasPathUnder(filePath, "server/internal/http/gen") ||
    hasPathUnder(filePath, "server/internal/store/sqlc") ||
    hasPathUnder(filePath, "server/proto/gen") ||
    hasPathUnder(filePath, "sdk/go/gen")
  ) {
    return false;
  }
  const parts = filePath.split("/");
  const baseName = parts[parts.length - 1] ?? "";
  if (
    baseName.startsWith("zz_generated.") ||
    baseName.endsWith(".gen.go") ||
    baseName.endsWith(".pb.go") ||
    baseName.endsWith("_gen.go")
  ) {
    return false;
  }
  for (let i = 0; i < parts.length - 1; i++) {
    if (COMMENTLINT_SKIP_SEGMENTS.has(parts[i])) {
      return false;
    }
  }
  return true;
}

const CHECK_COMMENTS_SKIP_SEGMENTS = new Set([
  ".git",
  ".build",
  "node_modules",
  "dist",
  "playwright-report",
  "test-results",
  "__pycache__",
  ".venv",
  ".pytest_cache",
  ".ruff_cache",
]);

function hasSkippedCommentSegment(relPath) {
  const parts = relPath.split("/");
  for (let i = 0; i < parts.length - 1; i++) {
    if (CHECK_COMMENTS_SKIP_SEGMENTS.has(parts[i])) {
      return true;
    }
  }
  return false;
}

function buildCommentHygieneCheck(repoRoot, mainChangedFiles) {
  const existingFiles = existingRepoPaths(repoRoot, mainChangedFiles);
  const hasGoTool = existsSync(join(repoRoot, "server/internal/tools/commentlint"));
  const hasNodeTool = existsSync(join(repoRoot, "scripts/check-comments.mjs"));

  const goFiles = hasGoTool
    ? existingFiles
        .filter(isCommentLintableGoPath)
        .map((f) => relative(join(repoRoot, "server"), join(repoRoot, f)).replaceAll("\\", "/"))
    : [];
  const pyFiles = hasNodeTool
    ? existingFiles.filter((f) => hasPathUnder(f, "sdk/python") && f.endsWith(".py") && !hasSkippedCommentSegment(f))
    : [];
  const tsFiles = hasNodeTool
    ? existingFiles.filter(
        (f) =>
          (hasPathUnder(f, "admin-web") || hasPathUnder(f, "sdk/typescript")) &&
          /\.(ts|tsx|js|jsx|mjs|cjs)$/.test(f) &&
          !hasSkippedCommentSegment(f),
      )
    : [];
  const allScriptFiles = [...tsFiles, ...pyFiles];

  if (goFiles.length === 0 && allScriptFiles.length === 0) return null;

  const displayParts = [];
  if (goFiles.length > 0) {
    displayParts.push(commandText("cd server && go run ./internal/tools/commentlint", goFiles));
  }
  if (allScriptFiles.length > 0) {
    displayParts.push(commandText("node scripts/check-comments.mjs", allScriptFiles));
  }

  const prepareCommentCommands = (root, env) => {
    if (goFiles.length > 0 && !commandExists("go", env)) {
      return { early: goBlockedResult() };
    }
    const hasTsCompiler = existsSync(join(root, "admin-web/node_modules/typescript"));
    const runnableScriptFiles = hasTsCompiler ? allScriptFiles : pyFiles;

    const commands = [];
    if (goFiles.length > 0) {
      commands.push({
        command: "go",
        args: ["run", "./internal/tools/commentlint", ...goFiles],
        cwd: join(root, "server"),
        displayCommand: "cd server && go run ./internal/tools/commentlint",
        displayArgs: goFiles,
      });
    }
    if (runnableScriptFiles.length > 0) {
      commands.push({
        command: process.execPath,
        args: ["scripts/check-comments.mjs", ...runnableScriptFiles],
        cwd: root,
        displayCommand: "node scripts/check-comments.mjs",
        displayArgs: runnableScriptFiles,
      });
    }
    return { commands, hasTsCompiler };
  };
  const finalizeCommentResult = (seqRes, hasTsCompiler) => {
    if (seqRes.status !== "PASS") {
      return seqRes;
    }
    if (tsFiles.length > 0 && !hasTsCompiler) {
      return {
        status: "BLOCKED",
        durationMs: seqRes.durationMs,
        reason: "admin-web/node_modules/typescript missing; cannot verify TypeScript/JavaScript comment hygiene",
      };
    }
    return seqRes;
  };

  return plannedCheck(
    {
      id: "comment-hygiene",
      layer: "L2",
      command: displayParts.join(" && "),
      reason: `diff-scoped comment hygiene: go=${goFiles.length}, ts=${tsFiles.length}, py=${pyFiles.length}`,
    },
    (root, { env = process.env } = {}) => {
      const prep = prepareCommentCommands(root, env);
      if (prep.early) return prep.early;
      const seqRes = prep.commands.length > 0 ? runCommandSequence(root, prep.commands, { env }) : { status: "PASS", durationMs: 0, reason: "" };
      return finalizeCommentResult(seqRes, prep.hasTsCompiler);
    },
    async (root, { env = process.env, runLimited } = {}) => {
      const prep = prepareCommentCommands(root, env);
      if (prep.early) return prep.early;
      const seqRes =
        prep.commands.length > 0
          ? await runCommandsParallelAsync(root, prep.commands, { env, runLimited })
          : { status: "PASS", durationMs: 0, reason: "" };
      return finalizeCommentResult(seqRes, prep.hasTsCompiler);
    },
  );
}

const EXIT_T3_NOT_RUN = 3;

function resolveOuterT3Gitlink(repoRoot, ref, { env = process.env } = {}) {
  if (!ref) return { ok: true, sha: null };
  const gitEnv = sanitizedGitEnv(env);
  if (ref === "HEAD") {
    const headState = probeGitHeadState(repoRoot, { env: gitEnv });
    if (!headState.ok) {
      return { ok: false, sha: null, reason: `git HEAD discovery failed while resolving t3code gitlink: ${headState.reason}` };
    }
    if (!headState.hasHead) {
      return { ok: true, sha: null };
    }
  }
  const res = runCmd("git", ["ls-tree", ref, "t3code"], { cwd: repoRoot, env: gitEnv });
  if (!res.ok) {
    return {
      ok: false,
      sha: null,
      reason: `git ls-tree ${ref} t3code failed: ${summarizeStderr(res)}`,
    };
  }
  for (const line of res.stdout.split("\n")) {
    const trimmed = line.trim();
    if (!trimmed) continue;
    const match = trimmed.match(/^160000\s+commit\s+([0-9a-f]{40})\s+t3code$/);
    if (match?.[1]) return { ok: true, sha: match[1] };
  }
  return { ok: true, sha: null };
}

function resolveOuterIndexT3Gitlink(repoRoot, { env = process.env } = {}) {
  const gitEnv = sanitizedGitEnv(env);
  const res = runCmd("git", ["ls-files", "--stage", "-z", "--", "t3code"], { cwd: repoRoot, env: gitEnv });
  if (!res.ok) {
    return {
      ok: false,
      sha: null,
      reason: `git ls-files --stage t3code failed: ${summarizeStderr(res)}`,
    };
  }
  let stageZeroSha = null;
  let sawUnmergedStage = false;
  for (const entry of res.stdout.split("\0")) {
    if (!entry) continue;
    const match = entry.match(/^160000\s+([0-9a-f]{40})\s+(\d+)\t(.+)$/);
    if (!match || match[3] !== "t3code") continue;
    if (match[2] === "0") {
      stageZeroSha = match[1];
    } else {
      sawUnmergedStage = true;
    }
  }
  if (!stageZeroSha && sawUnmergedStage) {
    return {
      ok: false,
      sha: null,
      reason: "t3code gitlink has unmerged index stages in outer repository",
    };
  }
  return { ok: true, sha: stageZeroSha };
}

function openT3SubmoduleWorktree(repoRoot, { env = process.env, missingReason = "t3code directory missing" } = {}) {
  const t3Dir = join(repoRoot, "t3code");
  if (!existsSync(t3Dir)) {
    return { ok: false, reason: missingReason };
  }
  let canonT3Dir;
  try {
    canonT3Dir = realpathSync(t3Dir);
  } catch (err) {
    return {
      ok: false,
      reason: `failed to canonicalize t3code directory: ${String(err?.message || err)}`,
    };
  }
  const gitEnv = sanitizedGitEnv(env);
  const topRes = runCmd("git", ["-C", canonT3Dir, "rev-parse", "--show-toplevel"], {
    cwd: canonT3Dir,
    env: gitEnv,
  });
  if (!topRes.ok || !topRes.stdout.trim()) {
    return { ok: false, reason: "t3code submodule is not a valid git working tree" };
  }
  let canonTop = "";
  try {
    canonTop = realpathSync(topRes.stdout.trim());
  } catch {
    canonTop = "";
  }
  if (canonTop !== canonT3Dir) {
    return { ok: false, reason: "t3code submodule is not initialized" };
  }
  const headState = probeGitHeadState(canonT3Dir, { env: gitEnv });
  if (!headState.ok) {
    return { ok: false, reason: `t3code HEAD verification failed: ${headState.reason}` };
  }
  return { ok: true, canonT3Dir, headState };
}

function resolveOuterBaselineT3Gitlink(repoRoot, baseRef, { env = process.env } = {}) {
  const gitEnv = sanitizedGitEnv(env);
  const outerHeadState = probeGitHeadState(repoRoot, { env: gitEnv });
  if (!outerHeadState.ok) {
    return {
      ok: false,
      sha: null,
      reason: `git HEAD discovery failed while resolving t3code gitlink: ${outerHeadState.reason}`,
    };
  }
  const outerHead = outerHeadState.hasHead
    ? resolveOuterT3Gitlink(repoRoot, "HEAD", { env: gitEnv })
    : { ok: true, sha: null };
  if (!outerHead.ok) {
    return outerHead;
  }
  return resolveOuterCommitBaselineT3Gitlink(repoRoot, baseRef, outerHeadState, outerHead, { env: gitEnv });
}

function buildT3codePreflightCheck(repoRoot, changedFiles, { baseRef = null, env = process.env } = {}) {
  const explicitT3Files = changedFiles
    .filter((filePath) => filePath.startsWith("t3code/"))
    .map((filePath) => filePath.slice("t3code/".length));
  const planGitlink =
    explicitT3Files.length === 0 ? resolveOuterBaselineT3Gitlink(repoRoot, baseRef, { env }) : { ok: true, sha: null };
  const planArgs = [];
  if (planGitlink.ok && planGitlink.sha) {
    planArgs.push("--base", planGitlink.sha);
  }
  if (explicitT3Files.length > 0) {
    planArgs.push("--", ...explicitT3Files);
  }

  const prepareT3Run = (root, env) => {
    const runtimeArgs = [];
    if (explicitT3Files.length === 0) {
      const liveGitlink = resolveOuterBaselineT3Gitlink(root, baseRef, { env });
      if (!liveGitlink.ok) {
        return { early: { status: "BLOCKED", durationMs: 0, reason: liveGitlink.reason } };
      }
      if (liveGitlink.sha) {
        runtimeArgs.push("--base", liveGitlink.sha);
      }
    } else {
      runtimeArgs.push("--", ...explicitT3Files);
    }

    if (!existsSync(join(root, "scripts/t3code-fast-check.sh"))) {
      return {
        early: {
          status: "BLOCKED",
          durationMs: 0,
          reason: "scripts/t3code-fast-check.sh missing from repository",
        },
      };
    }
    if (!commandExists("bash", env)) {
      return { early: { status: "BLOCKED", durationMs: 0, reason: "bash not found in PATH" } };
    }
    return { runtimeArgs };
  };
  const formatT3Result = (res) => {
    if (res.ok) {
      return {
        status: "PASS",
        durationMs: res.durationMs,
        reason: summarizeStderr(res) || "t3code fast inner-loop checks passed",
      };
    }
    if (res.status === EXIT_T3_NOT_RUN) {
      return {
        status: "NOT RUN",
        durationMs: res.durationMs,
        reason: summarizeStderr(res) || "no fast-checkable t3code changes in single-shot scope",
      };
    }
    return {
      status: res.status === EXIT_BLOCKED ? "BLOCKED" : "FAIL",
      durationMs: res.durationMs,
      reason: summarizeStderr(res),
    };
  };

  return plannedCheck(
    {
      id: "t3code-preflight",
      layer: "L2/L3",
      command: commandText("./scripts/t3code-fast-check.sh", planArgs),
      preBlockedReason: !planGitlink.ok ? planGitlink.reason : undefined,
      reason:
        explicitT3Files.length > 0
          ? `fast diff-scoped t3code fmt/lint/colocated tests for ${explicitT3Files.length} file(s)`
          : !planGitlink.ok
            ? planGitlink.reason
            : planGitlink.sha
              ? `fast diff-scoped t3code fmt/lint/colocated tests against outer gitlink ${planGitlink.sha.slice(0, 10)}`
              : "fast diff-scoped t3code fmt/lint/colocated tests when t3code working tree has edits",
    },
    (root, { env = process.env } = {}) => {
      const prep = prepareT3Run(root, env);
      if (prep.early) return prep.early;
      return formatT3Result(runCmd("bash", ["scripts/t3code-fast-check.sh", ...prep.runtimeArgs], { cwd: root, env }));
    },
    async (root, { env = process.env, runLimited = (fn) => fn() } = {}) =>
      runLimited(async () => {
        const prep = prepareT3Run(root, env);
        if (prep.early) return prep.early;
        return formatT3Result(
          await runCmdAsync("bash", ["scripts/t3code-fast-check.sh", ...prep.runtimeArgs], { cwd: root, env }),
        );
      }),
  );
}

export function resolveT3CloseoutBaseline(repoRoot, { baseRef = null, env = process.env } = {}) {
  const effectiveOuterRef = baseRef || "HEAD";
  if (!repoRoot) {
    return {
      status: "unavailable",
      sha: null,
      outerRef: effectiveOuterRef,
      reason: "repository root not provided; supply explicit <base-t3code-sha>",
    };
  }
  const outer = resolveOuterBaselineT3Gitlink(repoRoot, baseRef, { env });
  if (!outer.ok) {
    return {
      status: "unavailable",
      sha: null,
      outerRef: effectiveOuterRef,
      reason: outer.reason,
    };
  }
  if (!outer.sha) {
    return {
      status: "unavailable",
      sha: null,
      outerRef: effectiveOuterRef,
      reason: `no t3code gitlink entry found at outer ref '${effectiveOuterRef}'`,
    };
  }

  const gitEnv = sanitizedGitEnv(env);
  const t3 = openT3SubmoduleWorktree(repoRoot, { env: gitEnv });
  if (!t3.ok) {
    return {
      status: "unavailable",
      sha: outer.sha,
      outerRef: effectiveOuterRef,
      reason: t3.reason,
    };
  }
  const { canonT3Dir, headState } = t3;

  const verifyCommit = runCmd(
    "git",
    ["-C", canonT3Dir, "rev-parse", "--verify", "--quiet", `${outer.sha}^{commit}`],
    { cwd: canonT3Dir, env: gitEnv },
  );
  if (!verifyCommit.ok) {
    return {
      status: "unavailable",
      sha: outer.sha,
      outerRef: effectiveOuterRef,
      reason: `baseline commit ${outer.sha.slice(0, 10)} is not present in t3code submodule (shallow clone or unfetched history)`,
    };
  }
  if (headState.hasHead) {
    const mb = runCmd("git", ["-C", canonT3Dir, "merge-base", outer.sha, "HEAD"], {
      cwd: canonT3Dir,
      env: gitEnv,
    });
    if (!mb.ok || !mb.stdout.trim()) {
      return {
        status: "unavailable",
        sha: outer.sha,
        outerRef: effectiveOuterRef,
        reason: `cannot compute merge-base between ${outer.sha.slice(0, 10)} and t3code HEAD`,
      };
    }
  }

  return {
    status: "resolved",
    sha: outer.sha,
    outerRef: effectiveOuterRef,
    reason: null,
  };
}

function isIgnoredT3InnerPath(relPath) {
  return (
    hasPathUnder(relPath, "node_modules") ||
    relPath.includes("/node_modules/") ||
    hasPathUnder(relPath, "dist") ||
    relPath.includes("/dist/") ||
    hasPathUnder(relPath, "dist-electron") ||
    relPath.includes("/dist-electron/") ||
    hasPathUnder(relPath, ".repos") ||
    hasPathUnder(relPath, ".vite-plus") ||
    relPath.includes("/.vite-plus/") ||
    hasPathUnder(relPath, "packages/opengent-sdk/lib") ||
    relPath === "routeTree.gen.ts" ||
    relPath.endsWith("/routeTree.gen.ts")
  );
}

function resolveOuterCommitBaselineT3Gitlink(repoRoot, baseRef, outerHeadState, outerHead, { env = process.env } = {}) {
  if (!baseRef || baseRef === "HEAD") {
    return { ok: true, sha: outerHead.sha };
  }
  const gitEnv = sanitizedGitEnv(env);
  const verify = runCmd("git", ["rev-parse", "--verify", "--quiet", `${baseRef}^{commit}`], {
    cwd: repoRoot,
    env: gitEnv,
  });
  if (!verify.ok) {
    return {
      ok: false,
      sha: null,
      reason: `git base ref ${JSON.stringify(baseRef)} is unavailable`,
    };
  }
  if (!outerHeadState.hasHead) {
    return {
      ok: false,
      sha: null,
      reason: `cannot compare --base ${JSON.stringify(baseRef)} against an unborn git HEAD`,
    };
  }
  const outerMb = runCmd("git", ["merge-base", baseRef, "HEAD"], { cwd: repoRoot, env: gitEnv });
  const outerMbSha = outerMb.ok ? outerMb.stdout.trim() : "";
  if (!outerMbSha) {
    const rawBase = resolveOuterT3Gitlink(repoRoot, baseRef, { env: gitEnv });
    return {
      ok: false,
      sha: rawBase.ok ? rawBase.sha : null,
      reason: `cannot compute outer merge-base between ${JSON.stringify(baseRef)} and HEAD`,
    };
  }
  return resolveOuterT3Gitlink(repoRoot, outerMbSha, { env: gitEnv });
}

export function collectT3SubmoduleChangedFiles(repoRoot, { baseRef = null, env = process.env } = {}) {
  const effectiveOuterRef = baseRef || "HEAD";
  if (!repoRoot) {
    return {
      status: "unavailable",
      baselineRef: null,
      reason: "repository root not provided",
      files: [],
    };
  }
  const gitEnv = sanitizedGitEnv(env);
  const outerHeadState = probeGitHeadState(repoRoot, { env: gitEnv });
  if (!outerHeadState.ok) {
    return {
      status: "unavailable",
      baselineRef: null,
      reason: outerHeadState.reason,
      files: [],
    };
  }
  const outerHead = outerHeadState.hasHead ? resolveOuterT3Gitlink(repoRoot, "HEAD", { env: gitEnv }) : { ok: true, sha: null };
  if (!outerHead.ok) {
    return {
      status: "unavailable",
      baselineRef: null,
      reason: outerHead.reason,
      files: [],
    };
  }
  const commitBase = resolveOuterCommitBaselineT3Gitlink(repoRoot, baseRef, outerHeadState, outerHead, { env: gitEnv });
  if (!commitBase.ok) {
    return {
      status: "unavailable",
      baselineRef: commitBase.sha,
      reason: commitBase.reason,
      files: [],
    };
  }
  const outerIndex = resolveOuterIndexT3Gitlink(repoRoot, { env: gitEnv });
  if (!outerIndex.ok) {
    return {
      status: "unavailable",
      baselineRef: commitBase.sha,
      reason: outerIndex.reason,
      files: [],
    };
  }
  if (!commitBase.sha && !outerHead.sha && !outerIndex.sha) {
    return {
      status: "not_applicable",
      baselineRef: null,
      reason: null,
      files: [],
    };
  }

  const t3 = openT3SubmoduleWorktree(repoRoot, {
    env: gitEnv,
    missingReason: commitBase.sha
      ? "t3code directory missing"
      : `no t3code gitlink entry found at outer ref '${effectiveOuterRef}'`,
  });
  if (!t3.ok) {
    return {
      status: "unavailable",
      baselineRef: commitBase.sha,
      reason: t3.reason,
      files: [],
    };
  }
  const { canonT3Dir, headState } = t3;

  const innerFiles = new Set();
  const addInnerList = (stdout) => {
    for (const rawEntry of stdout.split("\0")) {
      const rel = String(rawEntry || "").replaceAll("\\", "/").replace(/^\.\//, "").trim();
      if (!rel || isIgnoredT3InnerPath(rel)) continue;
      innerFiles.add(`t3code/${rel}`);
    }
  };

  const wtCmds = [
    ["-C", canonT3Dir, "diff", "--no-renames", "--name-only", "-z", "--diff-filter=ACMRTD", "--"],
    ["-C", canonT3Dir, "diff", "--cached", "--no-renames", "--name-only", "-z", "--diff-filter=ACMRTD", "--"],
    ["-C", canonT3Dir, "ls-files", "--others", "--exclude-standard", "-z"],
  ];
  if (headState.hasHead) {
    wtCmds.unshift(["-C", canonT3Dir, "diff", "--no-renames", "--name-only", "-z", "--diff-filter=ACMRTD", "HEAD", "--"]);
  }
  for (const args of wtCmds) {
    const r = runCmd("git", args, { cwd: canonT3Dir, env: gitEnv });
    if (!r.ok) {
      return {
        status: "unavailable",
        baselineRef: commitBase.sha,
        reason: `t3code working-tree git discovery failed: ${summarizeStderr(r)}`,
        files: [],
      };
    }
    addInnerList(r.stdout);
  }

  let unavailableReason = null;
  const recordUnavailable = (msg) => {
    if (!unavailableReason) unavailableReason = msg;
  };

  const transitionMap = new Map();
  const addTransition = (fromSha, toSha, fromLabel, toLabel, useEndpointTreeDiff) => {
    if (!fromSha || !toSha || fromSha === toSha) return;
    const key = `${fromSha}->${toSha}:${useEndpointTreeDiff ? "1" : "0"}`;
    if (transitionMap.has(key)) return;
    transitionMap.set(key, { fromSha, toSha, fromLabel, toLabel, useEndpointTreeDiff });
  };

  if (baseRef && baseRef !== "HEAD" && outerHead.sha !== commitBase.sha) {
    if (!commitBase.sha && outerHead.sha) {
      recordUnavailable(`no t3code gitlink entry found at outer merge-base for '${baseRef}'`);
    } else if (commitBase.sha && outerHead.sha) {
      addTransition(commitBase.sha, outerHead.sha, "outer merge-base gitlink", "outer HEAD gitlink", true);
    }
  }

  if (outerIndex.sha !== outerHead.sha) {
    if (!outerHead.sha && outerIndex.sha) {
      recordUnavailable("no t3code gitlink entry found at outer HEAD");
    } else if (outerHead.sha && outerIndex.sha) {
      addTransition(outerHead.sha, outerIndex.sha, "outer HEAD gitlink", "outer index gitlink", true);
    }
  }

  const knownOuterShas = new Set([commitBase.sha, outerHead.sha, outerIndex.sha].filter(Boolean));
  const activeOuterSha = outerIndex.sha || outerHead.sha || commitBase.sha;
  if (headState.hasHead) {
    const innerHeadRes = runCmd("git", ["-C", canonT3Dir, "rev-parse", "--verify", "--quiet", "HEAD^{commit}"], {
      cwd: canonT3Dir,
      env: gitEnv,
    });
    const innerHeadSha = innerHeadRes.ok ? innerHeadRes.stdout.trim() : "";
    if (!innerHeadSha) {
      return {
        status: "unavailable",
        baselineRef: commitBase.sha,
        reason: "failed to resolve inner t3code HEAD commit",
        files: [...innerFiles].sort(),
      };
    }
    if (activeOuterSha && !knownOuterShas.has(innerHeadSha)) {
      addTransition(activeOuterSha, innerHeadSha, "outer gitlink", "inner t3code HEAD", false);
    }
  } else if (activeOuterSha) {
    recordUnavailable("cannot compare outer gitlink against unborn t3code HEAD");
  }

  for (const tr of transitionMap.values()) {
    const verifyFrom = runCmd(
      "git",
      ["-C", canonT3Dir, "rev-parse", "--verify", "--quiet", `${tr.fromSha}^{commit}`],
      { cwd: canonT3Dir, env: gitEnv },
    );
    if (!verifyFrom.ok) {
      recordUnavailable(
        `baseline commit ${tr.fromSha.slice(0, 10)} (${tr.fromLabel}) is not present in t3code submodule (shallow clone or unfetched history)`,
      );
      continue;
    }
    const verifyTo = runCmd(
      "git",
      ["-C", canonT3Dir, "rev-parse", "--verify", "--quiet", `${tr.toSha}^{commit}`],
      { cwd: canonT3Dir, env: gitEnv },
    );
    if (!verifyTo.ok) {
      recordUnavailable(
        `target commit ${tr.toSha.slice(0, 10)} (${tr.toLabel}) is not present in t3code submodule (shallow clone, stale submodule checkout, or unfetched history)`,
      );
      continue;
    }
    let diffRangeArgs;
    if (tr.useEndpointTreeDiff) {
      diffRangeArgs = [tr.fromSha, tr.toSha];
    } else {
      const mb = runCmd("git", ["-C", canonT3Dir, "merge-base", tr.fromSha, tr.toSha], {
        cwd: canonT3Dir,
        env: gitEnv,
      });
      const mbSha = mb.ok ? mb.stdout.trim() : "";
      if (!mbSha) {
        recordUnavailable(
          `cannot compute merge-base between ${tr.fromSha.slice(0, 10)} and ${tr.toSha.slice(0, 10)} (${tr.toLabel})`,
        );
        continue;
      }
      if (mbSha === tr.toSha) {
        continue;
      }
      diffRangeArgs = [`${tr.fromSha}...${tr.toSha}`];
    }
    const committedDiff = runCmd(
      "git",
      ["-C", canonT3Dir, "diff", "--no-renames", "--name-only", "-z", "--diff-filter=ACMRTD", ...diffRangeArgs, "--"],
      { cwd: canonT3Dir, env: gitEnv },
    );
    if (!committedDiff.ok) {
      recordUnavailable(`t3code git diff for ${tr.toLabel} (${tr.toSha.slice(0, 10)}) failed: ${summarizeStderr(committedDiff)}`);
      continue;
    }
    addInnerList(committedDiff.stdout);
  }

  if (unavailableReason) {
    return {
      status: "unavailable",
      baselineRef: commitBase.sha,
      reason: unavailableReason,
      files: [...innerFiles].sort(),
    };
  }

  return {
    status: "resolved",
    baselineRef: commitBase.sha,
    reason: null,
    files: [...innerFiles].sort(),
  };
}

export function computePreCloseoutSuites(changedFiles, { repoRoot = null, baseRef = null, env = process.env } = {}) {
  if (!Array.isArray(changedFiles) || changedFiles.length === 0) return [];
  const suites = [];

  const changedE2ESpecs = changedFiles
    .filter((f) => /^admin-web\/e2e\/[^/]+\.spec\.ts$/.test(f))
    .map(adminWebRelativePath);
  const adminUiFlowChanged = changedFiles.some(
    (f) =>
      hasPathUnder(f, "admin-web/src/routes") ||
      hasPathUnder(f, "admin-web/src/components") ||
      /^admin-web\/src\/features\/[^/]+\/components\//.test(f) ||
      changedE2ESpecs.length > 0,
  );
  const adminChangedCount = changedFiles.filter(isAdminWebPath).length;
  if (adminUiFlowChanged) {
    const cmd =
      adminChangedCount >= 15
        ? "make e2e"
        : changedE2ESpecs.length > 0
          ? commandText("pnpm -C admin-web exec playwright test", changedE2ESpecs)
          : "pnpm -C admin-web exec playwright test e2e/<affected>.spec.ts";
    suites.push({
      id: "pre-closeout-playwright-e2e",
      phase: "pre-review",
      command: cmd,
      reason: "Admin Web routes/components/dialogs changed; run Playwright E2E before blind review and final make lint && make test",
    });
  }

  const profiles = new Set();
  if (
    changedFiles.some(
      (f) =>
        hasPathUnder(f, "server/internal/gateway") ||
        hasPathUnder(f, "server/internal/modelgateway") ||
        hasPathUnder(f, "server/internal/egress") ||
        hasPathUnder(f, "server/internal/secret") ||
        hasPathUnder(f, "server/internal/authz") ||
        hasPathUnder(f, "server/internal/ratelimit"),
    )
  ) {
    profiles.add("security");
  }
  if (changedFiles.some((f) => hasPathUnder(f, "server/internal/lifecycle") || hasPathUnder(f, "server/internal/snapshot"))) {
    profiles.add("recovery");
  }
  if (
    changedFiles.some(
      (f) =>
        hasPathUnder(f, "server/internal/oginit") ||
        hasPathUnder(f, "server/internal/runtimeagent") ||
        hasPathUnder(f, "runtime") ||
        f.includes("runtime_verification") ||
        f.includes("runtime_rollout"),
    )
  ) {
    profiles.add("runtime");
  }
  if (
    changedFiles.some(
      (f) =>
        hasPathUnder(f, "server/internal/provider") ||
        hasPathUnder(f, "server/internal/nodeagent") ||
        hasPathUnder(f, "server/internal/operator"),
    )
  ) {
    profiles.add("provider");
  }
  for (const profile of profiles) {
    suites.push({
      id: `pre-closeout-harness-int-${profile}`,
      phase: "pre-review",
      command: `make harness-int PROFILE=${profile}`,
      reason: `Backend ${profile} boundary changed; execute real Docker/PG integration profile before blind review and final make lint && make test`,
    });
  }

  const goSourceCount = changedFiles.filter((f) => f.startsWith("server/") && f.endsWith(".go")).length;
  const storeOrIntTestChanged = changedFiles.some(
    (f) => hasPathUnder(f, "server/internal/store") || hasPathUnder(f, "server/test"),
  );
  if (storeOrIntTestChanged || goSourceCount >= 30) {
    suites.push({
      id: "pre-closeout-go-integration",
      phase: "pre-review",
      command:
        goSourceCount >= 30
          ? "make test-int"
          : "cd server && go test -tags=integration -p 1 ./internal/store/... ./test -run '<TargetedTest>'",
      reason:
        goSourceCount >= 30
          ? `Broad backend refactor (${goSourceCount} Go files); run make test-int before blind review and final closeout`
          : "Store/SQL or server/test integration files changed; execute -tags=integration tests before blind review (compiling alone is not coverage)",
    });
  }

  const t3Changed = changedFiles.some((f) => isT3codePath(f));
  if (t3Changed) {
    const baseline = resolveT3CloseoutBaseline(repoRoot, { baseRef, env });
    const refArg = baseline.sha || "<base-t3code-sha>";
    suites.push({
      id: "post-review-t3code-changed",
      phase: "post-review",
      baselineStatus: baseline.status,
      baselineRef: baseline.sha,
      ...(baseline.reason ? { baselineError: baseline.reason } : {}),
      command: `cd t3code && ./node_modules/.bin/vp run check:changed ${refArg} --compact`,
      reason:
        baseline.status === "resolved"
          ? `t3code changed against outer ${baseline.outerRef} gitlink ${baseline.sha.slice(0, 10)}; iterate with './scripts/t3code-fast-check.sh --fix [--browser]' across inner-loop & review rounds, then run once after blind review returns approved`
          : `t3code outer ${baseline.outerRef} baseline unavailable (${baseline.reason}); supply an explicit reachable <base-t3code-sha> once after blind review returns approved (argless check:changed defaults to t3code origin/main and misses merged gitlink updates)`,
    });
  }

  return suites;
}

const BOUNDARY_MATRIX_RULES = [
  {
    id: "parser-config-grammar",
    requiredCases:
      "quoting/escaping, backslash line continuations across all keys, %(prefix)/~user interpolation, empty directives, ASCII control chars (0x00-0x1F/0x7F), and malformed/trailing tokens",
    literalPaths: [
      "t3code/apps/server/src/workspace/WorkspaceFolders.ts",
      "t3code/apps/server/src/opengent/WorkspaceFolders.ts",
      "t3code/apps/server/src/workspace/TaskFolders.ts",
      "t3code/packages/shared/src/cloneUrl.ts",
      "t3code/packages/shared/src/mcpUrlSafety.ts",
      "t3code/packages/contracts/src/agentTools.ts",
      "t3code/packages/shared/src/agentTools.ts",
      "server/internal/gateway/cors_contract_test.go",
      "server/internal/oginit/lenient_json.go",
      "server/internal/registry/inspect.go",
      "server/internal/registry/variant.go",
    ],
    matchesPattern: (f) => /(?:^|\/)[^/]*(?:parser|lexer|grammar)[^/]*\.(?:go|ts|tsx|mjs)$/i.test(f),
  },
  {
    id: "path-symlink-cleanup-containment",
    requiredCases:
      "multi-hop/chained symlinks and Git metadata ([include]/[includeIf]/config.worktree/alternates), missing/HEAD-less/unborn targets, post-open FD/inode identity (O_CREAT|O_EXCL and hardlinks), fsGroup setgid stripping (chmod a-s), and decoupling cleanup stop-protection from repository discovery",
    literalPaths: [
      "t3code/apps/server/src/opengent/filesystem.ts",
      "t3code/apps/server/src/workspace/WorkspaceFileSystem.ts",
      "t3code/apps/server/src/workspace/WorkspaceFolders.ts",
      "t3code/apps/server/src/opengent/WorkspaceFolders.ts",
      "t3code/apps/server/src/workspace/TaskFolders.ts",
      "scripts/t3code-fast-check.sh",
      "server/internal/provider/k8s/render.go",
    ],
    matchesPattern: (f) =>
      (hasPathUnder(f, "server/internal/oginit") && /(?:^|\/)ephemeral[^/]*\.go$/.test(f)) ||
      hasPathUnder(f, "server/internal/provider/docker") ||
      hasPathUnder(f, "server/internal/provider/sandbox"),
  },
  {
    id: "secret-scrubbing-and-destination-binding",
    requiredCases:
      "environment + project overrides, non-exclusive HTTP + stdio MCP fields (url/serverUrl/headers/env/oauth/args/execution-affecting env), ${VAR} env-ref preservation vs redacted-sentinel rejection, Smart-HTTP method/query/header allowlists, and cross-restart/degraded-tmpfs fail-closed state",
    literalPaths: [
      "server/internal/oginit/cross_instance_secrets.go",
      "t3code/apps/server/src/mcpServerSecrets.ts",
      "t3code/apps/server/src/mcp/AgentMcpServers.ts",
      "t3code/apps/server/src/serverSettings.ts",
      "t3code/packages/shared/src/serverSettings.ts",
      "t3code/packages/contracts/src/settings.ts",
      "t3code/apps/server/src/auth/ServerSecretStore.ts",
      "t3code/packages/client-runtime/src/mcpServerForm.ts",
      "t3code/apps/web/src/components/settings/McpServerDialog.tsx",
      "t3code/apps/web/src/opengent/cloudSecretPatchGuard.ts",
      "t3code/apps/web/src/opengent/syncLocalSettingsToCloud.ts",
      "t3code/apps/desktop/src/opengent/syncLocalSecrets.ts",
      "t3code/apps/server/src/sourceControl/ServerGitTransportProxy.ts",
    ],
    matchesPattern: (f) =>
      /^t3code\/(?:apps|packages)\/.*\/mcpServer(?:Form|Editor|Sheet|Secrets)(?:\.logic)?\.tsx?$/.test(f) ||
      hasPathUnder(f, "server/internal/secret") ||
      hasPathUnder(f, "server/internal/egress"),
  },
  {
    id: "trust-domain-draft-and-session-epoch",
    requiredCases:
      "(partitionId, authGen, environmentId) revocation epochs, delayed pre-logout/pre-switch async writes, special/URL-encoded storage key prefixes (queued-edit:/:question-), and stale catalog/connectionId bindings",
    literalPaths: [
      "t3code/apps/web/src/opengent/trustDomain.ts",
      "t3code/apps/web/src/opengent/draftPartitionStorage.ts",
      "t3code/apps/web/src/lib/voiceRecordingStore.ts",
      "t3code/apps/web/src/opengent/cloudStorageWrapper.ts",
      "t3code/apps/web/src/opengent/useOpengentCloudRuntime.ts",
      "t3code/apps/mobile-nitro/src/state/threadOutbox.logic.ts",
      "t3code/apps/mobile-nitro/src/state/threadOutbox.ts",
      "t3code/apps/mobile/src/state/threadOutboxDelivery.ts",
      "t3code/packages/client-runtime/src/state/threadOutbox.ts",
      "t3code/apps/server/src/auth/EnvironmentAuth.ts",
      "t3code/apps/server/src/auth/EnvironmentAuthPolicy.ts",
      "t3code/apps/desktop/src/backend/DesktopLocalEnvironmentAuth.ts",
      "t3code/apps/server/src/auth/PairingGrantStore.ts",
      "t3code/apps/server/src/opengent/RuntimeAccessHttp.ts",
    ],
    matchesPattern: (f) =>
      /^t3code\/(?:apps|packages)\/.*\/threadOutbox(?:Delivery)?(?:\.logic)?\.tsx?$/.test(f),
  },
].map((rule) => ({
  ...rule,
  literalSet: new Set(rule.literalPaths),
  matches(f) {
    return this.literalSet.has(f) || this.matchesPattern(f);
  },
}));

export function getBoundaryMatrixLiteralPaths() {
  return [...new Set(BOUNDARY_MATRIX_RULES.flatMap((rule) => rule.literalPaths))].sort();
}

function isBoundaryTestOnlyPath(filePath) {
  if (filePath === "server/internal/gateway/cors_contract_test.go") return false;
  return (
    filePath.endsWith("_test.go") ||
    filePath.endsWith(".test.ts") ||
    filePath.endsWith(".test.tsx") ||
    filePath.endsWith(".spec.ts") ||
    filePath.endsWith(".spec.tsx") ||
    filePath.endsWith(".test.mjs")
  );
}

export function computeBoundaryMatrixClasses(changedFiles) {
  if (!Array.isArray(changedFiles) || changedFiles.length === 0) return [];
  const normalized = [
    ...new Set(
      changedFiles
        .map((raw) => String(raw || "").replaceAll("\\", "/").replace(/^\.\//, "").trim())
        .filter((f) => f.length > 0 && !isBoundaryTestOnlyPath(f)),
    ),
  ].sort();
  if (normalized.length === 0) return [];

  const matchedClasses = [];
  for (const rule of BOUNDARY_MATRIX_RULES) {
    const matchedFiles = normalized.filter((f) => rule.matches(f));
    if (matchedFiles.length > 0) {
      matchedClasses.push({
        id: rule.id,
        matchedFiles,
        requiredCases: rule.requiredCases,
      });
    }
  }
  return matchedClasses;
}

export function computeReviewSequencingHint(changedFiles, { repoRoot = null, baseRef = null, env = process.env } = {}) {
  if (!Array.isArray(changedFiles) || changedFiles.length === 0) return null;
  const triggers = [];
  if (changedFiles.some((f) => isT3codePath(f))) {
    triggers.push("t3code");
  }
  if (
    changedFiles.some(
      (f) =>
        hasPathUnder(f, "server/internal/auth") ||
        hasPathUnder(f, "server/internal/authz") ||
        hasPathUnder(f, "server/internal/secret") ||
        hasPathUnder(f, "server/internal/gateway") ||
        hasPathUnder(f, "server/internal/modelgateway") ||
        hasPathUnder(f, "server/internal/egress") ||
        hasPathUnder(f, "server/internal/lifecycle") ||
        hasPathUnder(f, "server/internal/oginit") ||
        hasPathUnder(f, "server/internal/provider") ||
        hasPathUnder(f, "server/internal/snapshot"),
    )
  ) {
    triggers.push("security-isolation");
  }
  if (
    changedFiles.some(
      (f) =>
        hasPathUnder(f, ".factory") ||
        hasPathUnder(f, "server/internal/tools/factoryctl") ||
        hasPathUnder(f, ".agents/skills") ||
        hasPathUnder(f, "scripts") ||
        f === "AGENTS.md" ||
        f === "Makefile",
    )
  ) {
    triggers.push("workflow-harness");
  }
  let t3SubmoduleDiscovery = null;
  let classificationInputs = changedFiles;
  if (changedFiles.includes("t3code") && repoRoot) {
    t3SubmoduleDiscovery = collectT3SubmoduleChangedFiles(repoRoot, { baseRef, env });
    if (t3SubmoduleDiscovery.files.length > 0) {
      classificationInputs = [...changedFiles, ...t3SubmoduleDiscovery.files];
    }
  }
  const boundaryMatrices = computeBoundaryMatrixClasses(classificationInputs);
  if (triggers.length === 0 && boundaryMatrices.length > 0) {
    triggers.push("boundary-matrix");
  }
  if (triggers.length === 0) return null;

  const t3BoundaryDiscovery =
    t3SubmoduleDiscovery && t3SubmoduleDiscovery.status !== "not_applicable"
      ? {
          status: t3SubmoduleDiscovery.status,
          baselineRef: t3SubmoduleDiscovery.baselineRef,
          ...(t3SubmoduleDiscovery.reason ? { reason: t3SubmoduleDiscovery.reason } : {}),
        }
      : undefined;

  return {
    triggered: true,
    triggers,
    maxAutonomousReviewRounds: 2,
    gateOrder: "inner-loop -> boundary-matrix-self-audit -> blind-review-convergence (<=2 rounds) -> heavy-closeout-once",
    guidance: [
      "Inner-loop & review-fix rounds: run fast diff-scoped checks only ('make harness-preflight BASE=origin/main', './scripts/t3code-fast-check.sh --fix [--browser]', targeted 'go test -race ./internal/<pkg>').",
      "Whole-class boundary matrix before review/re-review: enumerate all input/key shapes, trust-domain/lifecycle transitions, and nil/malformed cases in one table test instead of reactive single-counterexample patches.",
      "Gate 10m+ heavy closeout suites ('make test-race', full 'make lint && make test', monorepo 'pnpm run check', dual Web builds) strictly AFTER blind review returns approved—never launch them in parallel with an unapproved review turn.",
    ],
    boundaryMatrices,
    ...(t3BoundaryDiscovery ? { t3BoundaryDiscovery } : {}),
  };
}

export function buildPreflightPlan(repoRoot, changedFiles, { baseRef = null, env = process.env } = {}) {
  const mainChangedFiles = changedFiles.filter((filePath) => !isT3codePath(filePath));
  const checks = [];
  if (changedFiles.length === 0) return checks;

  const migrationChanged = mainChangedFiles.some(isMigrationPath);
  if (baseRef) {
    checks.push(
      plannedCheck(
        {
          id: "git-migrations-immutable",
          layer: "L2",
          command: `git diff --no-renames --name-status -z ${baseRef} -- server/internal/store/migrations`,
          reason: `verify merged migration immutability against ${baseRef}`,
        },
        (root, { env = process.env } = {}) => checkGitMigrationImmutability(root, baseRef, { env }),
      ),
    );
  }
  if (migrationChanged) {
    checks.push(
      plannedSingleCmdCheck(
        {
          id: "go-migrations-guards",
          layer: "L2",
          command: "cd server && go test -short ./internal/store -run '^TestMigrations(Static|Immutable)'",
          reason: "migration SQL or migrations.sum changed",
        },
        {
          cmd: "go",
          args: ["test", "-short", "./internal/store", "-run", "^TestMigrations(Static|Immutable)"],
          cwd: (root) => join(root, "server"),
          requireGo: true,
          passReason: "migration static and immutability guards passed",
        },
      ),
    );
  }

  const documentationChanged = mainChangedFiles.some(isDocumentationPath);
  const docContractChanged = mainChangedFiles.some(
    (filePath) => hasPathUnder(filePath, "docs") || hasPathUnder(filePath, "server/internal/doccontract"),
  );
  if (documentationChanged) {
    checks.push(
      plannedSingleCmdCheck(
        {
          id: "doc-links-and-headers",
          layer: "L2",
          command: "node scripts/check-doc-links.mjs",
          reason: "documentation, skill, README, AGENTS.md, or doccontract files changed",
        },
        {
          cmd: process.execPath,
          args: ["scripts/check-doc-links.mjs"],
          passReason: "documentation links and headers passed",
        },
      ),
    );
  }
  if (docContractChanged) {
    checks.push(
      plannedSingleCmdCheck(
        {
          id: "doccontract-go-tests",
          layer: "L2/L3",
          command: "cd server && go test -short ./internal/doccontract",
          reason: "docs or server/internal/doccontract files changed",
        },
        {
          cmd: "go",
          args: ["test", "-short", "./internal/doccontract"],
          cwd: (root) => join(root, "server"),
          requireGo: true,
          passReason: "doccontract tests passed",
        },
      ),
    );
  }

  if (mainChangedFiles.some(isFactoryPath)) {
    checks.push(
      plannedSingleCmdCheck(
        {
          id: "factory-spec-check",
          layer: "L2",
          command: "cd server && go run ./internal/tools/factoryctl check --repo ..",
          reason: "Factory spec, Makefile, AGENTS.md, or factoryctl files changed",
        },
        {
          cmd: "go",
          args: ["run", "./internal/tools/factoryctl", "check", "--repo", ".."],
          cwd: (root) => join(root, "server"),
          requireGo: true,
          passReason: "Factory spec check passed",
        },
      ),
    );
  }

  if (mainChangedFiles.some(isGoChangePath)) {
    if (mainChangedFiles.some((filePath) => filePath.startsWith("server/") && filePath.endsWith(".go"))) {
      checks.push(buildGoCmdWiringCheck());
    }
    checks.push(buildGoChangedPackagesCheck(repoRoot, mainChangedFiles));
  }

  if (mainChangedFiles.some(isOpenApiSdkPath)) {
    const tags = runCmd("git", ["tag", "--list", "v*", "--sort=-v:refname"], { cwd: repoRoot, env });
    const latestTag = tags.ok ? tags.stdout.split("\n").map((value) => value.trim()).filter(Boolean)[0] || null : null;
    const compatCommand = latestTag
      ? `make api-compat API_BASE=${latestTag} && (cd sdk/go && go test -short ./...)`
      : "make api-compat API_BASE=<latest-v*-tag> && (cd sdk/go && go test -short ./...)";
    checks.push(
      plannedCheck(
        {
          id: "openapi-and-sdk-go-compat",
          layer: "L2/L3",
          command: compatCommand,
          reason: latestTag
            ? `verify OpenAPI compatibility against ${latestTag} and preserve sdk/go ClientInterface compatibility`
            : "no v* release tag found, so OpenAPI compatibility cannot be verified",
        },
        (root, { env = process.env } = {}) => {
          if (!commandExists("go", env)) return goBlockedResult();
          if (!latestTag) return { status: "BLOCKED", durationMs: 0, reason: "no v* release tag found in local git refs" };
          const commands = [
            {
              command: "make",
              args: ["api-compat", `API_BASE=${latestTag}`],
              displayCommand: "make api-compat",
              displayArgs: [`API_BASE=${latestTag}`],
            },
            {
              command: "go",
              args: ["test", "-short", "./..."],
              cwd: join(root, "sdk/go"),
              displayCommand: "(cd sdk/go && go test -short ./...)",
              displayArgs: [],
            },
          ];
          return runCommandSequence(root, commands, { env });
        },
        async (root, { env = process.env, runLimited } = {}) => {
          if (!commandExists("go", env)) return goBlockedResult();
          if (!latestTag) return { status: "BLOCKED", durationMs: 0, reason: "no v* release tag found in local git refs" };
          const commands = [
            {
              command: "make",
              args: ["api-compat", `API_BASE=${latestTag}`],
              displayCommand: "make api-compat",
              displayArgs: [`API_BASE=${latestTag}`],
            },
            {
              command: "go",
              args: ["test", "-short", "./..."],
              cwd: join(root, "sdk/go"),
              displayCommand: "(cd sdk/go && go test -short ./...)",
              displayArgs: [],
            },
          ];
          return runCommandsParallelAsync(root, commands, { env, runLimited });
        },
      ),
    );
  }

  const adminPreflightScheduled =
    mainChangedFiles.some(isAdminWebPath) || mainChangedFiles.includes("server/api/openapi.yaml");
  if (adminPreflightScheduled) {
    checks.push(buildAdminWebPreflightCheck(repoRoot, mainChangedFiles));
  } else if (
    mainChangedFiles.some((f) => hasPathUnder(f, "server/internal") && f.endsWith(".go") && !f.endsWith("_test.go")) &&
    existsSync(join(repoRoot, "admin-web/src/features/audit/auditLabels.test.ts"))
  ) {
    checks.push(buildAdminWebAuditParityCheck(repoRoot));
  }

  const commentHygieneCheck = buildCommentHygieneCheck(repoRoot, mainChangedFiles);
  if (commentHygieneCheck) {
    checks.push(commentHygieneCheck);
  }

  const scriptTestFiles = collectScriptTestFiles(repoRoot, mainChangedFiles);
  if (scriptTestFiles.length > 0) {
    checks.push(
      plannedSingleCmdCheck(
        {
          id: "scripts-node-tests",
          layer: "L3",
          command: commandText("node --test", scriptTestFiles),
          reason: `scripts changed; running ${scriptTestFiles.length} Node script test file(s)`,
        },
        {
          cmd: process.execPath,
          args: ["--test", ...scriptTestFiles],
          transformEnv: sanitizedNodeTestEnv,
          passReason: `${scriptTestFiles.length} script test file(s) passed`,
        },
      ),
    );
  }

  const rootGuardChanged = mainChangedFiles.some(isRepoRootGuardPath);
  const rootPackageAlreadyChecked =
    mainChangedFiles.some(isGoChangePath) && collectChangedGoPackages(repoRoot, mainChangedFiles).includes(".");
  if (rootGuardChanged && !rootPackageAlreadyChecked) {
    checks.push(
      plannedSingleCmdCheck(
        {
          id: "repo-root-guards",
          layer: "L3",
          command: "cd server && go test -short .",
          reason: "workflow, Makefile, scripts, or server root test files changed",
        },
        {
          cmd: "go",
          args: ["test", "-short", "."],
          cwd: (root) => join(root, "server"),
          requireGo: true,
          passReason: "server root guard tests passed",
        },
      ),
    );
  }

  if (changedFiles.some(isT3codePath)) {
    checks.push(buildT3codePreflightCheck(repoRoot, changedFiles, { baseRef, env }));
  }
  return checks;
}

function preparePreflightRun(repoRoot, { baseRef = null, dryRun = false, env = process.env } = {}) {
  const changed = collectChangedFiles(repoRoot, baseRef, { env });
  if (!changed.ok) {
    return {
      earlyReport: {
        mode: "preflight",
        base: baseRef,
        status: "BLOCKED",
        exitCode: EXIT_BLOCKED,
        dryRun,
        reason: changed.reason,
        changedFiles: [],
        publishImpact: computePublishImpact(repoRoot, [], { env }),
        preCloseoutSuites: [],
        reviewSequencing: null,
        checks: [],
      },
    };
  }
  if (changed.files.length === 0) {
    return {
      earlyReport: {
        mode: "preflight",
        base: baseRef,
        status: dryRun ? "NOT RUN" : "PASS",
        exitCode: EXIT_PASS,
        dryRun,
        changedFiles: [],
        publishImpact: computePublishImpact(repoRoot, [], { env }),
        preCloseoutSuites: [],
        reviewSequencing: null,
        checks: [],
      },
    };
  }
  return {
    changedFiles: changed.files,
    plan: buildPreflightPlan(repoRoot, changed.files, { baseRef, env }),
  };
}

function dryRunPreflightChecks(plan) {
  return plan.map((check) =>
    check.preBlockedReason
      ? { ...check, status: "BLOCKED", reason: check.preBlockedReason, durationMs: 0 }
      : { ...check, status: "NOT RUN", durationMs: 0 },
  );
}

function finalizePreflightReport(
  repoRoot,
  changedFiles,
  checks,
  { baseRef = null, dryRun = false, env = process.env, publishImpact = null } = {},
) {
  const resolvedPublishImpact = publishImpact ?? computePublishImpact(repoRoot, changedFiles, { env });
  const preCloseoutSuites = computePreCloseoutSuites(changedFiles, { repoRoot, baseRef, env });
  const reviewSequencing = computeReviewSequencingHint(changedFiles, { repoRoot, baseRef, env });
  const exitCode = computeExitCode(checks);
  return {
    mode: "preflight",
    base: baseRef,
    status:
      exitCode === EXIT_BLOCKED
        ? "BLOCKED"
        : dryRun
          ? "NOT RUN"
          : exitCode === EXIT_PASS
            ? "PASS"
            : "FAIL",
    exitCode,
    dryRun,
    changedFiles,
    publishImpact: resolvedPublishImpact,
    preCloseoutSuites,
    reviewSequencing,
    checks,
  };
}

const PREFLIGHT_FAST_CHECK_IDS = new Set([
  "git-migrations-immutable",
  "go-cmd-wiring-parity",
  "doc-links-and-headers",
  "admin-web-audit-parity",
  "comment-hygiene",
  "factory-spec-check",
  "doccontract-go-tests",
  "go-migrations-guards",
]);

export function runPreflight(repoRoot, { baseRef = null, dryRun = false, env = process.env } = {}) {
  const prep = preparePreflightRun(repoRoot, { baseRef, dryRun, env });
  if (prep.earlyReport) return prep.earlyReport;
  const checks = dryRun
    ? dryRunPreflightChecks(prep.plan)
    : prep.plan.map((check) => ({ ...check, ...check.runner(repoRoot, { env }) }));
  return finalizePreflightReport(repoRoot, prep.changedFiles, checks, { baseRef, dryRun, env });
}

export async function runPreflightAsync(
  repoRoot,
  { baseRef = null, dryRun = false, env = process.env, concurrency = DEFAULT_PREFLIGHT_CONCURRENCY } = {},
) {
  const runLimited = createConcurrencyLimiter(concurrency);
  const prep = preparePreflightRun(repoRoot, { baseRef, dryRun, env });
  if (prep.earlyReport) return prep.earlyReport;
  const publishImpactPromise =
    concurrency > 1 && !dryRun ? computePublishImpactAsync(repoRoot, prep.changedFiles, { env }) : null;
  let checks;
  if (dryRun) {
    checks = dryRunPreflightChecks(prep.plan);
  } else {
    // Launch lightweight fast checks before heavy checks so sub-second checks (comment-hygiene,
    // doc-links, audit-parity) do not sit queued behind 20-30s golangci-lint / go test / tsc runs,
    // while preserving exact deterministic prep.plan ordering in the returned report.
    const indexed = prep.plan.map((check, index) => ({ check, index }));
    const orderedForLaunch = [
      ...indexed.filter(({ check }) => PREFLIGHT_FAST_CHECK_IDS.has(check.id)),
      ...indexed.filter(({ check }) => !PREFLIGHT_FAST_CHECK_IDS.has(check.id)),
    ];
    const resultsByIndex = new Array(prep.plan.length);
    await Promise.all(
      orderedForLaunch.map(async ({ check, index }) => {
        const result = check.asyncRunner
          ? await check.asyncRunner(repoRoot, { env, runLimited })
          : await runLimited(() => Promise.resolve(check.runner(repoRoot, { env })));
        resultsByIndex[index] = { ...check, ...result };
      }),
    );
    checks = resultsByIndex;
  }
  const publishImpact = publishImpactPromise
    ? await publishImpactPromise
    : await computePublishImpactAsync(repoRoot, prep.changedFiles, { env });
  return finalizePreflightReport(repoRoot, prep.changedFiles, checks, { baseRef, dryRun, env, publishImpact });
}

function summarizeStderr(res) {
  const combined = `${res.stderr}\n${res.stdout}`.trim();
  if (!combined) return `exit code ${res.status}`;
  const lines = combined.split("\n");
  return lines.slice(-12).join("\n");
}

export async function runFastChecks(repoRoot, { baseRef = null, requireApiCompat = false, env = process.env } = {}) {
  const checks = [];
  const tools = {
    go: commandExists("go", env),
    node: commandExists("node", env),
    pnpm: commandExists("pnpm", env),
    uv: commandExists("uv", env),
    docker: commandExists("docker", env),
  };

  checks.push({
    id: "toolchain-visibility",
    layer: "L6",
    status: "PASS",
    durationMs: 0,
    command: "which go node pnpm uv docker",
    reason: Object.entries(tools)
      .map(([k, v]) => `${k}=${v ? "ok" : "missing"}`)
      .join(", "),
  });

  // Launch independent read-only subprocess checks concurrently (doc links + 3 Go guard commands)
  // while overlapping fast in-process repository scans (inventory, wiring, optional git diff).
  const docPromise = runCmdAsync(process.execPath, ["scripts/check-doc-links.mjs"], { cwd: repoRoot, env });

  const serverDir = join(repoRoot, "server");
  const goGuardSpecs = [
    {
      id: "go-core-guards",
      layer: "L1/L2/L3",
      args: ["test", "-short", ".", "./internal/domain", "./internal/doccontract", "./internal/pkg/proptest"],
      command: "cd server && go test -short . ./internal/domain ./internal/doccontract ./internal/pkg/proptest",
      passReason: "conventions, workflows, domain, doccontract & proptest passed",
    },
    {
      id: "go-migrations-guards",
      layer: "L2",
      args: ["test", "-short", "./internal/store", "-run", "^TestMigrations(Static|Immutable)"],
      command: "cd server && go test -short ./internal/store -run '^TestMigrations(Static|Immutable)'",
      passReason: "static SQL rules & migrations.sum immutability passed",
    },
    {
      id: "go-gateway-cred-parity",
      layer: "L3",
      args: ["test", "-short", "./internal/gateway", "-run", "^TestInstanceAndPreviewStripIdenticalPlatformCredentials$"],
      command: "cd server && go test -short ./internal/gateway -run '^TestInstanceAndPreviewStripIdenticalPlatformCredentials$'",
      passReason: "instance & preview credential stripping parity passed",
    },
  ];
  const goPromises = tools.go
    ? goGuardSpecs.map((spec) => runCmdAsync("go", spec.args, { cwd: serverDir, env }))
    : null;

  // 2. Skill symlink parity (.agents/skills/* -> .claude/skills/*)
  const inv = collectInventory(repoRoot);
  const brokenSymlinks = inv.productTrack.skillSymlinks.filter((s) => !s.claudeSymlinkValid);

  // 2b. Production server/internal/* -> server/cmd/* reachability guard (pure Node, <20ms)
  const wiringRes = evaluateGoCmdWiring(repoRoot);

  // 4. Optional git merge-base migration immutability check
  const gitMigCheck = baseRef
    ? checkGitMigrationImmutability(repoRoot, baseRef, { env })
    : {
        id: "git-migrations-immutable",
        layer: "L2",
        status: "NOT RUN",
        durationMs: 0,
        command: "pass --base <ref> to enable git-diff check (migrations.sum already enforced above)",
        reason: "no --base provided",
      };

  const [docRes, goResults] = await Promise.all([
    docPromise,
    goPromises ? Promise.all(goPromises) : Promise.resolve(null),
  ]);

  // Assemble checks in deterministic order matching historical CLI/JSON schema.
  // 1. Doc links, headers, index, skill links
  checks.push({
    id: "doc-links-and-headers",
    layer: "L2",
    status: docRes.ok ? "PASS" : docRes.notFound ? "BLOCKED" : "FAIL",
    durationMs: docRes.durationMs,
    command: "node scripts/check-doc-links.mjs",
    reason: docRes.ok ? "all docs & skill links/headers valid" : summarizeStderr(docRes),
  });

  // 2. Skill symlink parity
  checks.push({
    id: "skill-symlink-parity",
    layer: "L6",
    status: brokenSymlinks.length === 0 ? "PASS" : "FAIL",
    durationMs: 0,
    command: "verify .agents/skills/* <-> .claude/skills/*",
    reason:
      brokenSymlinks.length === 0
        ? `${inv.productTrack.skillSymlinks.length} skill symlink(s) verified`
        : `missing/broken .claude/skills symlink for: ${brokenSymlinks.map((s) => s.skill).join(", ")}`,
  });

  // 2b. Go cmd wiring parity
  checks.push({
    id: "go-cmd-wiring-parity",
    layer: "L2",
    status: wiringRes.status,
    durationMs: wiringRes.durationMs,
    command: "verify every production server/internal/* package is reachable from server/cmd/*",
    reason: wiringRes.reason,
  });

  // 3. Go fast guards (preserved exact order: go-core-guards, go-migrations-guards, go-gateway-cred-parity)
  if (!tools.go) {
    for (const spec of goGuardSpecs) {
      checks.push({
        id: spec.id,
        layer: "L2/L3",
        status: "BLOCKED",
        durationMs: 0,
        command: "go test ...",
        reason: "go toolchain not found in PATH",
      });
    }
  } else {
    for (let i = 0; i < goGuardSpecs.length; i++) {
      const spec = goGuardSpecs[i];
      const res = goResults[i];
      checks.push({
        id: spec.id,
        layer: spec.layer,
        status: res.ok ? "PASS" : res.notFound ? "BLOCKED" : "FAIL",
        durationMs: res.durationMs,
        command: spec.command,
        reason: res.ok ? spec.passReason : summarizeStderr(res),
      });
    }
  }

  // 4. Optional git merge-base migration immutability check
  checks.push(gitMigCheck);

  // 5. api-compat explicit status (never silently PASS when v* tag is missing)
  const latestTag = inv.repo.latestReleaseTag;
  if (!latestTag) {
    checks.push({
      id: "api-compat-readiness",
      layer: "L2",
      status: requireApiCompat ? "BLOCKED" : "NOT RUN",
      durationMs: 0,
      command: "make api-compat",
      reason: "no v* release tag found in local git refs (never reported as PASS)",
    });
  } else {
    checks.push({
      id: "api-compat-readiness",
      layer: "L2",
      status: "NOT RUN",
      durationMs: 0,
      command: `make api-compat API_BASE=${latestTag}`,
      reason: `base tag ${latestTag} available; run explicitly when changing server/api/openapi.yaml`,
    });
  }

  return { checks, tools, inventory: inv };
}

function runIntProfile(repoRoot, profileName, { dryRun = false } = {}) {
  const profile = INT_PROFILES[profileName];
  if (!profile) {
    return {
      exitCode: EXIT_FAIL,
      report: {
        mode: "int",
        status: "FAIL",
        reason: `unknown profile ${JSON.stringify(profileName)}; expected one of: ${Object.keys(INT_PROFILES).join(", ")}`,
      },
    };
  }

  const pattern = `^(${profile.tests.map((t) => t.name).join("|")})$`;
  const args = ["test", "-tags=integration", "-count=1", "-json", "-p", "1", "-timeout", "15m", "./test", "-run", pattern];
  const cmdDisplay = `cd server && go ${args.map((a) => (a.includes("|") ? `'${a}'` : a)).join(" ")}`;

  if (dryRun) {
    return {
      exitCode: EXIT_PASS,
      report: {
        mode: "int",
        profile: profileName,
        description: profile.description,
        status: "NOT RUN",
        dryRun: true,
        command: cmdDisplay,
        allowlist: profile.tests,
      },
    };
  }

  if (!commandExists("go")) {
    return {
      exitCode: EXIT_BLOCKED,
      report: { mode: "int", profile: profileName, status: "BLOCKED", command: cmdDisplay, reason: "go toolchain not found" },
    };
  }
  const dockerCheck = runCmd("docker", ["info"], { cwd: repoRoot });
  if (!dockerCheck.ok) {
    return {
      exitCode: EXIT_BLOCKED,
      report: {
        mode: "int",
        profile: profileName,
        status: "BLOCKED",
        command: cmdDisplay,
        reason: "Docker daemon unavailable (required by testcontainers integration suite)",
      },
    };
  }

  const res = runCmd("go", args, { cwd: join(repoRoot, "server") });
  const verified = verifyAllowlistedTests(profile.tests, res.stdout);
  const ok = res.ok && verified.ok;
  return {
    exitCode: ok ? EXIT_PASS : EXIT_FAIL,
    report: {
      mode: "int",
      profile: profileName,
      description: profile.description,
      status: ok ? "PASS" : "FAIL",
      durationMs: res.durationMs,
      command: cmdDisplay,
      results: verified.results,
      stderr: ok ? "" : summarizeStderr(res),
    },
  };
}

function computeExitCode(checks) {
  if (checks.some((c) => c.status === "FAIL")) return EXIT_FAIL;
  if (checks.some((c) => c.status === "BLOCKED")) return EXIT_BLOCKED;
  return EXIT_PASS;
}

function parseArgs(argv) {
  const opts = {
    mode: "fast",
    base: null,
    profile: null,
    root: defaultRepoRoot(),
    json: false,
    dryRun: false,
    requireApiCompat: false,
  };
  for (let i = 0; i < argv.length; i++) {
    const a = argv[i];
    if (a === "--mode") opts.mode = argv[++i];
    else if (a === "--base") opts.base = argv[++i];
    else if (a === "--profile") opts.profile = argv[++i];
    else if (a === "--root") opts.root = resolve(argv[++i]);
    else if (a === "--json") opts.json = true;
    else if (a === "--dry-run") opts.dryRun = true;
    else if (a === "--require-api-compat") opts.requireApiCompat = true;
    else if (a === "--help" || a === "-h") opts.help = true;
    else {
      opts.unknownArg = a;
    }
  }
  return opts;
}

function printSuitesAndReviewSequencing(report) {
  const suites = Array.isArray(report.preCloseoutSuites) ? report.preCloseoutSuites : [];
  const preReviewSuites = suites.filter((s) => (s.phase || "pre-review") !== "post-review");
  const postReviewSuites = suites.filter((s) => s.phase === "post-review");

  if (preReviewSuites.length > 0) {
    console.log("Pre-review E2E / Integration suites (run BEFORE blind review and final closeout gates):");
    for (const s of preReviewSuites) {
      console.log(`- \`${s.command}\` — ${s.reason}`);
    }
    console.log("");
  }
  if (report.reviewSequencing && report.reviewSequencing.triggered) {
    console.log(`Review & closeout sequencing (${report.reviewSequencing.triggers.join(", ")} -> \`${report.reviewSequencing.gateOrder}\`):`);
    for (const item of report.reviewSequencing.guidance) {
      console.log(`- ${item}`);
    }
    if (report.reviewSequencing.t3BoundaryDiscovery && report.reviewSequencing.t3BoundaryDiscovery.status === "unavailable") {
      console.log(
        `- Submodule boundary-matrix discovery unavailable (${report.reviewSequencing.t3BoundaryDiscovery.reason}); inspect inner t3code diff manually before blind review.`,
      );
    }
    if (Array.isArray(report.reviewSequencing.boundaryMatrices) && report.reviewSequencing.boundaryMatrices.length > 0) {
      const maxRounds = report.reviewSequencing.maxAutonomousReviewRounds || 2;
      console.log(
        `- Boundary-matrix classes matched (table-test full class matrix BEFORE review; cap autonomous ping-pong at <= ${maxRounds} rounds):`,
      );
      for (const bm of report.reviewSequencing.boundaryMatrices) {
        console.log(`  - \`${bm.id}\` (${bm.matchedFiles.join(", ")}): ${bm.requiredCases}`);
      }
    }
    console.log("");
  }
  if (postReviewSuites.length > 0) {
    console.log("Post-review closeout suites (run ONCE after blind review returns approved):");
    for (const s of postReviewSuites) {
      console.log(`- \`${s.command}\` — ${s.reason}`);
    }
    console.log("");
  }
}

function printMarkdown(report) {
  if (report.mode === "fast") {
    console.log(`# OpenGent Harness Fast Audit (${report.status})\n`);
    console.log("| Check | Layer | Status | Duration | Detail |");
    console.log("| --- | --- | --- | ---: | --- |");
    for (const c of report.checks) {
      const detail = String(c.reason || "").replaceAll("\n", " ").replaceAll("|", "\\|").slice(0, 140);
      console.log(`| \`${c.id}\` | ${c.layer} | **${c.status}** | ${c.durationMs}ms | ${detail} |`);
    }
    return;
  }
  if (report.mode === "preflight") {
    console.log(`# OpenGent Harness Preflight (${report.status})\n`);
    if (report.reason) console.log(`> ${report.reason}\n`);
    console.log(`Changed files (${report.changedFiles.length}): ${report.changedFiles.slice(0, 20).join(", ") || "<none>"}\n`);
    const impactSummary = formatPublishImpactSummary(report.publishImpact);
    if (impactSummary) console.log(`${impactSummary}\n`);
    printSuitesAndReviewSequencing(report);
    if (report.checks.length === 0) {
      console.log("No affected preflight checks.\n");
      return;
    }
    if (!report.dryRun) {
      const unverified = report.checks.filter((c) => c.status === "NOT RUN");
      if (unverified.length > 0) {
        console.log(
          `Unverified checks (NOT RUN): ${unverified.map((c) => `${c.id} (${String(c.reason || "").replaceAll("\n", " ")})`).join("; ")}\n`,
        );
      }
    }
    console.log("| Check | Layer | Status | Duration | Detail |");
    console.log("| --- | --- | --- | ---: | --- |");
    for (const check of report.checks) {
      const detail = String(check.reason || "").replaceAll("\n", " ").replaceAll("|", "\\|").slice(0, 180);
      console.log(`| \`${check.id}\` | ${check.layer} | **${check.status}** | ${check.durationMs}ms | ${detail} |`);
    }
    return;
  }
  if (report.mode === "inventory") {
    const { repo, codeTrack: ct, productTrack: pt } = report.inventory;
    console.log(`# OpenGent Dual-Track Harness Inventory (HEAD: \`${repo.gitHead || "unknown"}\`)\n`);
    console.log("## Code Track (L1–L6 Raw Facts)");
    console.log(`- \`server/internal/service\`: ${ct.serviceProdFiles} prod files / ${ct.serviceTestFiles} test files`);
    console.log(`- Top 5 largest service files: ${ct.topServiceFiles.map((x) => `${x.file} (${x.lines}L)`).join(", ")}`);
    console.log(`- SQL migrations: ${ct.migrationsSqlCount} files, \`migrations.sum\`: ${ct.migrationsSumCount} entries (parity=${ct.migrationsSumParity})`);
    console.log(`- Property tests: ${ct.propTestFilesCount} Go \`*_prop_test.go\`, admin-web \`proptest.ts\`=${ct.adminWebPropTestPresent}`);
    console.log(`- Fuzz targets: ${ct.fuzzTargetsCount} | Model checkers: ${ct.modelCheckFiles.length} | DocContract docs: ${ct.docContractDocs.length}`);
    console.log(`- Admin Web: ${ct.adminWebTestFilesCount} Vitest files, ${ct.adminWebE2ESpecsCount} Playwright specs`);
    console.log(
      `- Bidirectional depguard rules: RV->Eval blocked=${ct.evalImportGuardPresent}, Eval->Fleet/Infra blocked=${ct.evalFleetGuardPresent}`,
    );
    console.log(
      `- Fault injection wrapper (provider/faulty)=${ct.providerFaultyPresent} | Weekly deep sweep workflow=${ct.weeklyHarnessWorkflowPresent}\n`,
    );
    console.log("## Product Track (Runtime / Sandbox / Eval Readiness Facts)");
    console.log(`- Sandbox drivers (${pt.sandboxDrivers.length}): ${pt.sandboxDrivers.join(", ")}`);
    console.log(`- D-129/D-142 opt-in switches documented: ${pt.optInSwitchCount}`);
    const openItemsText = !pt.prdOpenItemsParsed
      ? "UNKNOWN (failed to locate §18.2 open-items marker in docs/design/prd-opengent.md)"
      : pt.prdOpenItems.length
        ? pt.prdOpenItems.join(", ")
        : "none (all #1-#31 resolved)";
    console.log(`- PRD §18.2 open items (do not unilaterally resolve): ${openItemsText}`);
    console.log(
      `- Gateway Replay plugin=${pt.replayGatewayPluginPresent} | og-init selfcheck=${pt.selfcheckExists} | run_verify=${pt.runVerifyPresent} | internal/eval=${pt.evalPackagePresent}`,
    );
    console.log(`- Active design plans: ${pt.designPlanDocs.map((d) => `${d.file} (${d.status})`).join("; ")}`);
    console.log(`- Skill symlinks (.agents -> .claude): ${pt.skillSymlinks.map((s) => `${s.skill}=${s.claudeSymlinkValid}`).join(", ")}`);
    return;
  }
  if (report.mode === "changed") {
    console.log(`# OpenGent Changed-Surface Routing (${report.status})\n`);
    if (report.reason) console.log(`> ${report.reason}\n`);
    console.log(`Changed files (${report.changedFiles.length}): ${report.changedFiles.slice(0, 20).join(", ") || "<none>"}\n`);
    const impactSummary = formatPublishImpactSummary(report.publishImpact);
    if (impactSummary) console.log(`${impactSummary}\n`);
    printSuitesAndReviewSequencing(report);
    for (const m of report.routing.matched) {
      console.log(`## ${m.surface} (${m.verdict})`);
      console.log(`- Red line / stop gate: ${m.redLine}`);
      console.log(`- Files: ${m.files.join(", ")}`);
      for (const inv of m.invariants) console.log(`- Invariant: ${inv}`);
      for (const cmd of m.commands) console.log(`- Run: \`${cmd}\``);
      console.log("");
    }
    if (report.routing.unmatched.length > 0) {
      console.log(`Unclassified files (${report.routing.unmatched.length}): ${report.routing.unmatched.join(", ")}\n`);
    }
    if (report.migrationCheck) {
      console.log(`Migration immutability check: **${report.migrationCheck.status}** — ${report.migrationCheck.reason}`);
    }
    return;
  }
  if (report.mode === "int") {
    console.log(`# OpenGent Risk-Profile Integration Run: \`${report.profile}\` (${report.status})\n`);
    if (report.description) console.log(`> ${report.description}\n`);
    if (report.command) console.log(`Command: \`${report.command}\`\n`);
    if (report.reason) console.log(`Reason: ${report.reason}\n`);
    if (report.allowlist) {
      for (const t of report.allowlist) console.log(`- \`${t.name}\` [${t.kind}]`);
    }
    if (report.results) {
      for (const r of report.results) {
        const extra = r.reason ? ` — ${r.reason}` : r.elapsedSec != null ? ` (${r.elapsedSec}s)` : "";
        console.log(`- **${r.status}** \`${r.name}\` [${r.kind}]${extra}`);
      }
    }
  }
}

async function main() {
  const opts = parseArgs(process.argv.slice(2));
  if (opts.help) {
    console.log(
      "Usage: node scripts/harness-audit.mjs --mode <fast|preflight|inventory|changed|int> [--base <ref>] [--profile <security|provider|recovery|runtime>] [--dry-run] [--json]",
    );
    process.exit(EXIT_PASS);
  }
  if (opts.unknownArg) {
    console.error(`unknown argument: ${opts.unknownArg}`);
    process.exit(EXIT_FAIL);
  }

  let exitCode = EXIT_PASS;
  let report;

  if (opts.mode === "fast") {
    const res = await runFastChecks(opts.root, { baseRef: opts.base, requireApiCompat: opts.requireApiCompat });
    exitCode = computeExitCode(res.checks);
    const status = exitCode === EXIT_PASS ? "PASS" : exitCode === EXIT_BLOCKED ? "BLOCKED" : "FAIL";
    report = { mode: "fast", status, exitCode, checks: res.checks, tools: res.tools };
  } else if (opts.mode === "preflight") {
    report = await runPreflightAsync(opts.root, { baseRef: opts.base, dryRun: opts.dryRun });
    exitCode = report.exitCode;
  } else if (opts.mode === "inventory") {
    const inv = collectInventory(opts.root);
    report = { mode: "inventory", status: "PASS", exitCode: EXIT_PASS, inventory: inv };
  } else if (opts.mode === "changed") {
    const changed = collectChangedFiles(opts.root, opts.base);
    if (!changed.ok) {
      exitCode = EXIT_BLOCKED;
      report = {
        mode: "changed",
        status: "BLOCKED",
        exitCode,
        base: opts.base,
        reason: changed.reason,
        changedFiles: [],
        publishImpact: computePublishImpact(opts.root, []),
        preCloseoutSuites: [],
        reviewSequencing: null,
        routing: { matched: [], unmatched: [] },
        migrationCheck: null,
      };
    } else {
      const routing = classifyChangedFiles(changed.files);
      const publishImpact = computePublishImpact(opts.root, changed.files);
      const preCloseoutSuites = computePreCloseoutSuites(changed.files, {
        repoRoot: opts.root,
        baseRef: opts.base,
      });
      const reviewSequencing = computeReviewSequencingHint(changed.files, {
        repoRoot: opts.root,
        baseRef: opts.base,
      });
      const migrationCheck = opts.base ? checkGitMigrationImmutability(opts.root, opts.base) : null;
      exitCode = migrationCheck && migrationCheck.status === "FAIL" ? EXIT_FAIL : migrationCheck && migrationCheck.status === "BLOCKED" ? EXIT_BLOCKED : EXIT_PASS;
      const status = exitCode === EXIT_PASS ? "PASS" : exitCode === EXIT_BLOCKED ? "BLOCKED" : "FAIL";
      report = {
        mode: "changed",
        status,
        exitCode,
        base: opts.base,
        changedFiles: changed.files,
        publishImpact,
        preCloseoutSuites,
        reviewSequencing,
        routing,
        migrationCheck,
      };
    }
  } else if (opts.mode === "int") {
    const r = runIntProfile(opts.root, opts.profile, { dryRun: opts.dryRun });
    exitCode = r.exitCode;
    report = { ...r.report, exitCode };
  } else {
    console.error(`unknown mode: ${opts.mode}`);
    process.exit(EXIT_FAIL);
  }

  if (opts.json) {
    console.log(JSON.stringify(report, null, 2));
  } else {
    printMarkdown(report);
  }
  process.exitCode = exitCode;
}

if (process.argv[1] && import.meta.url === pathToFileURL(resolve(process.argv[1])).href) {
  await main();
}
