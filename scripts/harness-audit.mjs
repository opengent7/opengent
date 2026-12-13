#!/usr/bin/env node
// OpenGent 7-Layer Verification & Product Harness CLI（零第三方依赖，离线快速、跨端可执行）。
//
// 模式：
//   --mode fast       离线快速门禁（文档链接、Go conventions/domain/doccontract/proptest/migrations/gateway 凭据对等、工具链显式可见性；可选 --base <ref> 检查迁移 git diff）
//   --mode inventory  双轨事实盘点（Code Track L1–L6 + Product Track Runtime/Sandbox/Eval 就绪度；仅输出客观事实，不打主观分）
//   --mode changed    按当前变更（已提交 + 暂存 + 工作区 + 未跟踪）路由到双轨不变量、内循环命令与未决止停检查（传 --base <ref> 时一并核验合并迁移不可变）
//   --mode int        按风险 Profile 运行白名单集成测试（--profile security|provider|recovery|runtime；解析 go test -json 防止零匹配假绿；支持 --dry-run）
//
// 通用结果语义与退出码：
//   PASS (0)    所有必需项实际执行且满足断言
//   FAIL (1)    至少一项检测到确定性违反
//   BLOCKED (2) 必需工具、Docker、发布标签或 git 基线缺失（绝不静默假绿或回退 HEAD~1）
//   NOT RUN     本轮显式未选中的检查项

import { spawnSync } from "node:child_process";
import { existsSync, lstatSync, readdirSync, readFileSync, statSync } from "node:fs";
import { dirname, join, relative, resolve } from "node:path";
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
    description: "Provider 一致性契约（Docker Node 为真实本机容器；Daytona / Vercel 为 Fake 替身，不等同真实云验收）",
    tests: [
      { name: "TestProviderConformanceDockerNode", kind: "real-docker" },
      { name: "TestDaytonaConformanceFake", kind: "fake" },
      { name: "TestVercelConformanceFake", kind: "fake" },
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
      "模拟/Fake 通过不得冒充真实云沙箱或 K8s 验收；Compute Fleet 扩缩容受 PRD §18.2 #29/#30 约束",
    ],
    commands: [
      "cd server && go test -short ./internal/domain/... ./internal/lifecycle/... ./internal/nodeagent/... ./internal/provider/sandbox/...",
      "make harness-int PROFILE=recovery",
    ],
    redLine: "D-068 / PRD §18.2 #29, #30",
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
    redLine: "D-129 / D-142 / D-144 / PRD §18.2 #28-#30",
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
      "pnpm -C admin-web typecheck && pnpm -C admin-web lint && pnpm -C admin-web test",
    ],
    redLine: "Fast inner-loop / i18n parity",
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

function runCmd(cmd, args, { cwd, env } = {}) {
  const started = Date.now();
  const res = spawnSync(cmd, args, {
    cwd,
    env: env ?? process.env,
    encoding: "utf8",
    maxBuffer: 20 * 1024 * 1024,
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

function commandExists(cmd) {
  const r = spawnSync("which", [cmd], { encoding: "utf8" });
  return !r.error && r.status === 0 && r.stdout.trim().length > 0;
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

export function checkGitMigrationImmutability(repoRoot, baseRef) {
  const started = Date.now();
  const verify = runCmd("git", ["rev-parse", "--verify", "--quiet", `${baseRef}^{commit}`], { cwd: repoRoot });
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
    { cwd: repoRoot },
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
  const packageEvents = [];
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
    } else if (ev.Action === "pass" || ev.Action === "fail" || ev.Action === "skip") {
      packageEvents.push(ev);
    }
  }
  return { testStates, packageEvents };
}

export function verifyAllowlistedTests(allowlist, rawJson) {
  const { testStates } = parseGoTestJson(rawJson);
  const results = [];
  let failed = false;
  for (const item of allowlist) {
    const state = testStates.get(item.name);
    if (!state || !state.terminal) {
      failed = true;
      results.push({ name: item.name, kind: item.kind, status: "FAIL", reason: "did not execute (0-match or aborted)" });
    } else if (state.terminal === "pass") {
      results.push({ name: item.name, kind: item.kind, status: "PASS", elapsedSec: state.elapsed });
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
  if (existsSync(prdPath)) {
    const raw = readFileSync(prdPath, "utf8");
    const openIdx = raw.indexOf("新的待决问题：");
    if (openIdx >= 0) {
      const nextSec = raw.indexOf("\n---", openIdx);
      const section = nextSec > openIdx ? raw.slice(openIdx, nextSec) : raw.slice(openIdx);
      for (const m of section.matchAll(/^\|\s*(\d+)\s*\|/gm)) {
        prdOpenItems.push(`#${m[1]}`);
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

function collectChangedFiles(repoRoot, baseRef) {
  const files = new Set();
  if (baseRef) {
    const verify = runCmd("git", ["rev-parse", "--verify", "--quiet", `${baseRef}^{commit}`], { cwd: repoRoot });
    if (!verify.ok) {
      return {
        ok: false,
        reason: `git base ref ${JSON.stringify(baseRef)} is unavailable (refusing silent fallback to HEAD~1)`,
        files: [],
      };
    }
    const committed = runCmd("git", ["diff", "--name-only", "-z", `${baseRef}...HEAD`], { cwd: repoRoot });
    if (committed.ok) {
      for (const p of committed.stdout.split("\0").filter(Boolean)) files.add(p);
    }
  }
  for (const args of [
    ["diff", "--name-only", "-z"],
    ["diff", "--cached", "--name-only", "-z"],
    ["ls-files", "--others", "--exclude-standard", "-z"],
  ]) {
    const r = runCmd("git", args, { cwd: repoRoot });
    if (r.ok) {
      for (const p of r.stdout.split("\0").filter(Boolean)) files.add(p);
    }
  }
  return { ok: true, files: [...files].sort() };
}

function summarizeStderr(res) {
  const combined = `${res.stderr}\n${res.stdout}`.trim();
  if (!combined) return `exit code ${res.status}`;
  const lines = combined.split("\n");
  return lines.slice(-12).join("\n");
}

export function runFastChecks(repoRoot, { baseRef = null, requireApiCompat = false } = {}) {
  const checks = [];
  const tools = {
    go: commandExists("go"),
    node: commandExists("node"),
    pnpm: commandExists("pnpm"),
    uv: commandExists("uv"),
    docker: commandExists("docker"),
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

  // 1. Doc links, headers, index, skill links
  const docRes = runCmd(process.execPath, ["scripts/check-doc-links.mjs"], { cwd: repoRoot });
  checks.push({
    id: "doc-links-and-headers",
    layer: "L2",
    status: docRes.ok ? "PASS" : "FAIL",
    durationMs: docRes.durationMs,
    command: "node scripts/check-doc-links.mjs",
    reason: docRes.ok ? "all docs & skill links/headers valid" : summarizeStderr(docRes),
  });

  // 2. Skill symlink parity (.agents/skills/* -> .claude/skills/*)
  const inv = collectInventory(repoRoot);
  const brokenSymlinks = inv.productTrack.skillSymlinks.filter((s) => !s.claudeSymlinkValid);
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

  // 3. Go fast guards
  if (!tools.go) {
    for (const id of ["go-core-guards", "go-migrations-guards", "go-gateway-cred-parity"]) {
      checks.push({
        id,
        layer: "L2/L3",
        status: "BLOCKED",
        durationMs: 0,
        command: "go test ...",
        reason: "go toolchain not found in PATH",
      });
    }
  } else {
    const serverDir = join(repoRoot, "server");
    const core = runCmd(
      "go",
      ["test", "-short", ".", "./internal/domain", "./internal/doccontract", "./internal/pkg/proptest"],
      { cwd: serverDir },
    );
    checks.push({
      id: "go-core-guards",
      layer: "L1/L2/L3",
      status: core.ok ? "PASS" : "FAIL",
      durationMs: core.durationMs,
      command: "cd server && go test -short . ./internal/domain ./internal/doccontract ./internal/pkg/proptest",
      reason: core.ok ? "conventions, workflows, domain, doccontract & proptest passed" : summarizeStderr(core),
    });

    const mig = runCmd("go", ["test", "-short", "./internal/store", "-run", "^TestMigrations(Static|Immutable)"], {
      cwd: serverDir,
    });
    checks.push({
      id: "go-migrations-guards",
      layer: "L2",
      status: mig.ok ? "PASS" : "FAIL",
      durationMs: mig.durationMs,
      command: "cd server && go test -short ./internal/store -run '^TestMigrations(Static|Immutable)'",
      reason: mig.ok ? "static SQL rules & migrations.sum immutability passed" : summarizeStderr(mig),
    });

    const gw = runCmd(
      "go",
      ["test", "-short", "./internal/gateway", "-run", "^TestInstanceAndPreviewStripIdenticalPlatformCredentials$"],
      { cwd: serverDir },
    );
    checks.push({
      id: "go-gateway-cred-parity",
      layer: "L3",
      status: gw.ok ? "PASS" : "FAIL",
      durationMs: gw.durationMs,
      command: "cd server && go test -short ./internal/gateway -run '^TestInstanceAndPreviewStripIdenticalPlatformCredentials$'",
      reason: gw.ok ? "instance & preview credential stripping parity passed" : summarizeStderr(gw),
    });
  }

  // 4. Optional git merge-base migration immutability check
  if (baseRef) {
    checks.push(checkGitMigrationImmutability(repoRoot, baseRef));
  } else {
    checks.push({
      id: "git-migrations-immutable",
      layer: "L2",
      status: "NOT RUN",
      durationMs: 0,
      command: "pass --base <ref> to enable git-diff check (migrations.sum already enforced above)",
      reason: "no --base provided",
    });
  }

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
    console.log(`- PRD §18.2 open items (do not unilaterally resolve): ${pt.prdOpenItems.join(", ")}`);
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

function main() {
  const opts = parseArgs(process.argv.slice(2));
  if (opts.help) {
    console.log(
      "Usage: node scripts/harness-audit.mjs --mode <fast|inventory|changed|int> [--base <ref>] [--profile <security|provider|recovery|runtime>] [--dry-run] [--json]",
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
    const res = runFastChecks(opts.root, { baseRef: opts.base, requireApiCompat: opts.requireApiCompat });
    exitCode = computeExitCode(res.checks);
    const status = exitCode === EXIT_PASS ? "PASS" : exitCode === EXIT_BLOCKED ? "BLOCKED" : "FAIL";
    report = { mode: "fast", status, exitCode, checks: res.checks, tools: res.tools };
  } else if (opts.mode === "inventory") {
    const inv = collectInventory(opts.root);
    report = { mode: "inventory", status: "PASS", exitCode: EXIT_PASS, inventory: inv };
  } else if (opts.mode === "changed") {
    const changed = collectChangedFiles(opts.root, opts.base);
    if (!changed.ok) {
      exitCode = EXIT_BLOCKED;
      report = { mode: "changed", status: "BLOCKED", exitCode, reason: changed.reason, changedFiles: [], routing: { matched: [], unmatched: [] } };
    } else {
      const routing = classifyChangedFiles(changed.files);
      const migrationCheck = opts.base ? checkGitMigrationImmutability(opts.root, opts.base) : null;
      exitCode = migrationCheck && migrationCheck.status === "FAIL" ? EXIT_FAIL : migrationCheck && migrationCheck.status === "BLOCKED" ? EXIT_BLOCKED : EXIT_PASS;
      const status = exitCode === EXIT_PASS ? "PASS" : exitCode === EXIT_BLOCKED ? "BLOCKED" : "FAIL";
      report = { mode: "changed", status, exitCode, base: opts.base, changedFiles: changed.files, routing, migrationCheck };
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
  process.exit(exitCode);
}

if (process.argv[1] && import.meta.url === pathToFileURL(resolve(process.argv[1])).href) {
  main();
}
