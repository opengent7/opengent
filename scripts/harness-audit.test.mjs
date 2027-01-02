import assert from "node:assert/strict";
import { spawn } from "node:child_process";
import {
  appendFileSync,
  existsSync,
  mkdirSync,
  mkdtempSync,
  readdirSync,
  readFileSync,
  realpathSync,
  rmSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
import { availableParallelism, tmpdir } from "node:os";
import { dirname, join, resolve } from "node:path";
import { describe, test } from "node:test";
import { fileURLToPath } from "node:url";

import {
  analyzeGoCommandWiring,
  classifyChangedFiles,
  collectInventory,
  collectT3SubmoduleChangedFiles,
  computeBoundaryMatrixClasses,
  computePreCloseoutSuites,
  computePublishImpact,
  computeReviewSequencingHint,
  createConcurrencyLimiter,
  DEFAULT_PREFLIGHT_CONCURRENCY,
  evaluateGoBuildExpr,
  buildPreflightPlan,
  EXIT_BLOCKED,
  EXIT_FAIL,
  EXIT_PASS,
  getBoundaryMatrixLiteralPaths,
  GIT_HOOK_ENV_VARS,
  INT_PROFILES,
  parseGitDiffNameStatusZ,
  resolveT3CloseoutBaseline,
  runCmdAsync,
  runFastChecks,
  runPreflightAsync,
  sanitizedGitEnv,
  sanitizedNodeTestEnv,
  verifyAllowlistedTests,
} from "./harness-audit.mjs";
import {
  checkAuditLabels as checkAuditLabelsDirect,
  collectGoAuditLiteralsFromSource,
  DYNAMIC_SYSTEM_ACTIONS,
  parseOpenApiWriteOps,
} from "../admin-web/scripts/audit-labels-contract.mjs";
import { checkAuditLabels } from "../admin-web/scripts/check-audit-labels.mjs";

async function awaitAllSettledOrThrow(promises) {
  const settled = await Promise.allSettled(promises);
  const errors = settled.filter((r) => r.status === "rejected").map((r) => r.reason);
  if (errors.length === 1) throw errors[0];
  if (errors.length > 1) throw new AggregateError(errors, `${errors.length} parallel tasks failed`);
  return settled.map((r) => r.value);
}

for (const key of GIT_HOOK_ENV_VARS) {
  delete process.env[key];
}
const repoRoot = resolve(dirname(fileURLToPath(import.meta.url)), "..");
const cleanBaseEnv = sanitizedGitEnv(process.env);

const MAX_CAPTURE_BYTES = 16 * 1024 * 1024;

function spawnAsync(cmd, args, opts = {}) {
  return new Promise((resolvePromise) => {
    const child = spawn(cmd, args, {
      ...opts,
      stdio: opts.input !== undefined ? ["pipe", "pipe", "pipe"] : ["ignore", "pipe", "pipe"],
    });
    const stdoutChunks = [];
    const stderrChunks = [];
    let totalBytes = 0;
    let overflowed = false;
    const onData = (chunks) => (chunk) => {
      if (overflowed) return;
      totalBytes += chunk.length;
      if (totalBytes > MAX_CAPTURE_BYTES) {
        overflowed = true;
        try {
          child.kill("SIGKILL");
        } catch {
          // ignore
        }
        return;
      }
      chunks.push(chunk);
    };
    child.stdout.on("data", onData(stdoutChunks));
    child.stderr.on("data", onData(stderrChunks));
    child.on("error", (error) => {
      resolvePromise({
        status: null,
        signal: null,
        stdout: Buffer.concat(stdoutChunks).toString("utf8"),
        stderr: Buffer.concat(stderrChunks).toString("utf8"),
        error,
      });
    });
    child.on("close", (code, signal) => {
      const stdout = Buffer.concat(stdoutChunks).toString("utf8");
      const stderr = Buffer.concat(stderrChunks).toString("utf8");
      if (overflowed) {
        resolvePromise({
          status: code,
          signal,
          stdout,
          stderr,
          error: new Error(`${cmd} output exceeded ${MAX_CAPTURE_BYTES} bytes`),
        });
        return;
      }
      resolvePromise({ status: code, signal, stdout, stderr });
    });
    if (opts.input !== undefined) {
      child.stdin.end(opts.input);
    }
  });
}

describe("scripts-suite: harness-audit", { concurrency: Math.max(2, Math.min(6, availableParallelism())) }, () => {
test("parseGitDiffNameStatusZ parses NUL-delimited add/modify/delete/rename entries", async () => {
  const raw = [
    "A",
    "server/internal/store/migrations/20261213000000_new.sql",
    "M",
    "server/internal/store/migrations/00001_init.sql",
    "D",
    "server/internal/store/migrations/00002_old.sql",
    "R100",
    "server/internal/store/migrations/00003_a.sql",
    "server/internal/store/migrations/00003_b.sql",
    "",
  ].join("\0");
  const parsed = parseGitDiffNameStatusZ(raw);
  assert.equal(parsed.length, 4);
  assert.deepEqual(parsed[0], { status: "A", code: "A", path: "server/internal/store/migrations/20261213000000_new.sql" });
  assert.equal(parsed[1].code, "M");
  assert.equal(parsed[2].code, "D");
  assert.deepEqual(parsed[3], {
    status: "R100",
    code: "R",
    path: "server/internal/store/migrations/00003_a.sql",
    newPath: "server/internal/store/migrations/00003_b.sql",
  });
});

test("verifyAllowlistedTests rejects zero-match false greens and skipped tests", async () => {
  const allowlist = [
    { name: "TestAuthzMatrix", kind: "real-pg" },
    { name: "TestSecretRedLines", kind: "real-pg" },
  ];

  // Zero-match output must fail.
  const emptyRes = verifyAllowlistedTests(allowlist, "");
  assert.equal(emptyRes.ok, false);
  assert.equal(emptyRes.results[0].status, "FAIL");

  // One pass + one skip must fail.
  const partialJson = [
    JSON.stringify({ Action: "pass", Test: "TestAuthzMatrix", Elapsed: 1.2 }),
    JSON.stringify({ Action: "skip", Test: "TestSecretRedLines", Elapsed: 0 }),
  ].join("\n");
  const partialRes = verifyAllowlistedTests(allowlist, partialJson);
  assert.equal(partialRes.ok, false);
  assert.equal(partialRes.results[0].status, "PASS");
  assert.equal(partialRes.results[1].status, "FAIL");

  // All pass succeeds.
  const okJson = [
    JSON.stringify({ Action: "pass", Test: "TestAuthzMatrix", Elapsed: 1.2 }),
    JSON.stringify({ Action: "pass", Test: "TestSecretRedLines", Elapsed: 0.4 }),
  ].join("\n");
  const okRes = verifyAllowlistedTests(allowlist, okJson);
  assert.equal(okRes.ok, true);
  assert.equal(okRes.results.every((r) => r.status === "PASS"), true);

  // Parent pass with an unallowed skipped subtest must fail (no silent subtest false-green).
  const subSkipJson = [
    JSON.stringify({ Action: "pass", Test: "TestProviderConformanceDockerNode/ensure_runs", Elapsed: 0.2 }),
    JSON.stringify({ Action: "skip", Test: "TestProviderConformanceDockerNode/snapshot_and_restore", Elapsed: 0 }),
    JSON.stringify({ Action: "pass", Test: "TestProviderConformanceDockerNode", Elapsed: 1.5 }),
  ].join("\n");
  const subSkipRes = verifyAllowlistedTests(
    [{ name: "TestProviderConformanceDockerNode", kind: "real-docker" }],
    subSkipJson,
  );
  assert.equal(subSkipRes.ok, false);
  assert.equal(subSkipRes.results[0].status, "FAIL");
  assert.match(subSkipRes.results[0].reason, /snapshot_and_restore/);

  // Explicit allowedSkippedSubtests entry permits a declared capability skip while recording it.
  const allowedSubSkipRes = verifyAllowlistedTests(
    [
      {
        name: "TestProviderConformanceDockerNode",
        kind: "real-docker",
        allowedSkippedSubtests: [{ name: "snapshot_and_restore", reason: "tested separately" }],
      },
    ],
    subSkipJson,
  );
  assert.equal(allowedSubSkipRes.ok, true);
  assert.equal(allowedSubSkipRes.results[0].status, "PASS");
  assert.deepEqual(allowedSubSkipRes.results[0].allowedSkippedSubtests, ["snapshot_and_restore"]);
});

test("classifyChangedFiles maps dual-loop product and codebase surfaces", async () => {
  const res = classifyChangedFiles([
    "server/internal/gateway/preview.go",
    "server/internal/oginit/selfcheck.go",
    "server/internal/eval/scheduler.go",
    "server/internal/store/migrations/20261213_example.sql",
    "docs/archive/plan-verification-harness.md",
  ]);
  const ids = res.matched.map((m) => m.id).sort();
  assert.deepEqual(ids, ["agent-eval", "docs-harness-ci", "gateway-egress", "migrations-store", "runtime-oginit"]);
  assert.deepEqual(res.unmatched, []);
});

test("collectInventory extracts real dual-track facts from OpenGent repo", async () => {
  const inv = collectInventory(repoRoot);
  assert.ok(inv.codeTrack.serviceProdFiles > 100);
  assert.equal(inv.codeTrack.migrationsSumParity, true);
  assert.ok(inv.codeTrack.propTestFilesCount >= 10);
  assert.ok(inv.codeTrack.fuzzTargetsCount >= 10);
  assert.equal(inv.codeTrack.evalImportGuardPresent, true);
  assert.equal(inv.codeTrack.evalFleetGuardPresent, true);
  assert.equal(inv.codeTrack.providerFaultyPresent, true);
  assert.equal(inv.codeTrack.weeklyHarnessWorkflowPresent, true);
  assert.equal(inv.productTrack.runVerifyPresent, true);
  assert.equal(inv.productTrack.replayGatewayPluginPresent, true);
  assert.equal(inv.productTrack.evalPackagePresent, true);
  assert.ok(inv.productTrack.sandboxDrivers.includes("e2b"));
  assert.ok(inv.productTrack.sandboxDrivers.includes("opensandbox"));
  assert.equal(inv.productTrack.prdOpenItemsParsed, true);
  assert.deepEqual(inv.productTrack.prdOpenItems, []);
});

test("CLI returns BLOCKED (exit 2) when --base ref is missing (no silent HEAD~1 fallback)", async () => {
  const res = await spawnAsync(
    process.execPath,
    ["scripts/harness-audit.mjs", "--mode", "changed", "--base", "nonexistent-ref-999999", "--json"],
    { cwd: repoRoot, encoding: "utf8" },
  );
  assert.equal(res.status, EXIT_BLOCKED);
  const parsed = JSON.parse(res.stdout);
  assert.equal(parsed.status, "BLOCKED");
});

test("CLI --mode int --dry-run prints exact allowlist and Fake/Real markers", async () => {
  for (const name of Object.keys(INT_PROFILES)) {
    const res = await spawnAsync(
      process.execPath,
      ["scripts/harness-audit.mjs", "--mode", "int", "--profile", name, "--dry-run", "--json"],
      { cwd: repoRoot, encoding: "utf8" },
    );
    assert.equal(res.status, EXIT_PASS);
    const parsed = JSON.parse(res.stdout);
    assert.equal(parsed.status, "NOT RUN");
    assert.equal(parsed.allowlist.length, INT_PROFILES[name].tests.length);
  }
});

test("buildPreflightPlan routes OpenAPI and Admin Web changes to focused checks", async () => {
  const plan = buildPreflightPlan(repoRoot, [
    "admin-web/src/features/audit/auditResourceLink.ts",
    "server/api/openapi.yaml",
  ]);
  const checks = new Map(plan.map((check) => [check.id, check]));
  assert.ok(checks.has("openapi-and-sdk-go-compat"));
  assert.ok(checks.has("admin-web-preflight"));
  assert.ok(checks.get("go-changed-packages").command.includes("./internal/pkg/errs"));
  assert.ok(checks.get("admin-web-preflight").command.includes("src/conventions.test.ts"));
  assert.ok(checks.get("admin-web-preflight").command.includes("src/api/queryKeys.test.ts"));
  assert.ok(checks.get("admin-web-preflight").command.includes("src/features/audit/auditLabels.test.ts"));
  assert.ok(checks.get("admin-web-preflight").command.includes("src/i18n/noLiteralText.test.ts"));
  assert.ok(checks.get("admin-web-preflight").command.includes("src/features/audit/auditResourceLink.test.ts"));
  assert.equal(checks.get("admin-web-preflight").command.includes("pnpm -C admin-web test"), false);
});

test("buildPreflightPlan ignores deleted Admin Web files in file-level commands", async () => {
  const deletedPath = "admin-web/src/features/audit/DeletedWidget.tsx";
  const plan = buildPreflightPlan(repoRoot, [deletedPath]);
  const adminCheck = plan.find((check) => check.id === "admin-web-preflight");
  assert.ok(adminCheck);
  assert.equal(adminCheck.command.includes("DeletedWidget.tsx"), false);
  assert.equal(adminCheck.command.includes("src/conventions.test.ts"), true);
});

test("buildPreflightPlan returns no checks for an empty change set", async () => {
  assert.deepEqual(buildPreflightPlan(repoRoot, []), []);
});

test("CLI --mode preflight returns BLOCKED (exit 2) when --base ref is missing", async () => {
  const res = await spawnAsync(
    process.execPath,
    ["scripts/harness-audit.mjs", "--mode", "preflight", "--base", "nonexistent-ref-999999", "--json"],
    { cwd: repoRoot, encoding: "utf8" },
  );
  assert.equal(res.status, EXIT_BLOCKED);
  const parsed = JSON.parse(res.stdout);
  assert.equal(parsed.status, "BLOCKED");
});

test("buildPreflightPlan preserves repo-root-guards alongside subpackage Go checks", async () => {
  const plan = buildPreflightPlan(repoRoot, ["Makefile", "server/internal/gateway/preview.go"]);
  const ids = plan.map((check) => check.id);
  assert.ok(ids.includes("go-changed-packages"));
  assert.ok(ids.includes("repo-root-guards"));
  const goCmd = plan.find((check) => check.id === "go-changed-packages").command;
  assert.equal(goCmd.split("cd server &&").length - 1, 1);
});

test("buildPreflightPlan compiles server/test with -c (no TestMain Postgres startup) and falls back to go build on deleted Go packages", async () => {
  const intPlan = buildPreflightPlan(repoRoot, ["server/test/auth_integration_test.go"]);
  const intCheck = intPlan.find((check) => check.id === "go-changed-packages");
  assert.ok(intCheck);
  assert.equal(intCheck.command.includes("-c -o"), true);
  assert.equal(intCheck.command.includes("-run '^$'"), false);

  const deletedPkgPlan = buildPreflightPlan(repoRoot, ["server/internal/nonexistent_removed_pkg/removed.go"]);
  const deletedPkgCheck = deletedPkgPlan.find((check) => check.id === "go-changed-packages");
  assert.ok(deletedPkgCheck);
  assert.equal(deletedPkgCheck.command.includes("go build ./..."), true);
});

test("buildPreflightPlan routes script changes to colocated or full scripts/*.test.mjs suite", async () => {
  const colocatedPlan = buildPreflightPlan(repoRoot, ["scripts/harness-audit.mjs"]);
  const colocatedCheck = colocatedPlan.find((check) => check.id === "scripts-node-tests");
  assert.ok(colocatedCheck);
  assert.equal(colocatedCheck.command, "node --test scripts/harness-audit.test.mjs");

  const fallbackPlan = buildPreflightPlan(repoRoot, ["scripts/publish-changed.sh"]);
  const fallbackCheck = fallbackPlan.find((check) => check.id === "scripts-node-tests");
  assert.ok(fallbackCheck);
  assert.equal(fallbackCheck.command.includes("scripts/offline-and-publish.test.mjs"), true);
});

test("preflight runners report BLOCKED when go/pnpm toolchains or v* release tags are missing", async () => {
  const plan = buildPreflightPlan(repoRoot, [
    "AGENTS.md",
    "Makefile",
    "server/internal/gateway/preview.go",
    "server/api/openapi.yaml",
    "admin-web/src/features/audit/auditResourceLink.ts",
  ]);
  const emptyPathEnv = { PATH: "" };
  for (const id of ["factory-spec-check", "go-changed-packages", "openapi-and-sdk-go-compat", "admin-web-preflight", "repo-root-guards"]) {
    const check = plan.find((item) => item.id === id);
    assert.ok(check, `missing check ${id}`);
    const res = check.runner(repoRoot, { env: emptyPathEnv });
    assert.equal(res.status, "BLOCKED", `expected ${id} to be BLOCKED when PATH is empty`);
  }

  const tmpRepo = mkdtempSync(join(tmpdir(), "harness-no-tags-"));
  try {
    assert.equal((await spawnAsync("git", ["init", "-q"], { cwd: tmpRepo, env: cleanBaseEnv })).status, 0);
    const stubGoBin = join(tmpRepo, "stub-go-bin");
    mkdirSync(stubGoBin, { recursive: true });
    writeFileSync(join(stubGoBin, "go"), "#!/usr/bin/env bash\nexit 0\n", { mode: 0o755 });
    const untaggedPlan = buildPreflightPlan(tmpRepo, ["server/api/openapi.yaml"]);
    const apiCompatCheck = untaggedPlan.find((item) => item.id === "openapi-and-sdk-go-compat");
    assert.ok(apiCompatCheck);
    const res = apiCompatCheck.runner(tmpRepo, {
      env: { ...cleanBaseEnv, PATH: `${stubGoBin}:${cleanBaseEnv.PATH || ""}` },
    });
    assert.equal(res.status, "BLOCKED");
    assert.match(res.reason, /no v\* release tag/);
  } finally {
    rmSync(tmpRepo, { recursive: true, force: true });
  }
});

test("CLI --mode preflight --dry-run returns structured NOT RUN checks on both clean and diffed trees", async () => {
  for (const extraArgs of [[], ["--base", "HEAD~1"]]) {
    const res = await spawnAsync(
      process.execPath,
      ["scripts/harness-audit.mjs", "--mode", "preflight", ...extraArgs, "--dry-run", "--json"],
      { cwd: repoRoot, encoding: "utf8" },
    );
    assert.equal(res.status, EXIT_PASS);
    const parsed = JSON.parse(res.stdout);
    assert.equal(parsed.dryRun, true);
    assert.equal(parsed.status, "NOT RUN");
    assert.ok(Array.isArray(parsed.checks));
    assert.equal(parsed.checks.every((check) => check.status === "NOT RUN"), true);
  }
});

test("analyzeGoCommandWiring verifies real repo cmd reachability and catches orphaned production packages", async () => {
  const realWiring = analyzeGoCommandWiring(repoRoot);
  assert.equal(realWiring.available, true);
  assert.deepEqual(realWiring.unwiredPackages, []);
  assert.ok(realWiring.commands.includes("server"));
  assert.ok(realWiring.commands.includes("gateway"));
  assert.ok(realWiring.packageToCommands["internal/service"].includes("server"));
  assert.ok(realWiring.packageToCommands["internal/service"].includes("gateway"));

  assert.equal(evaluateGoBuildExpr("integration && linux", (t) => t === "linux"), false);
  assert.equal(evaluateGoBuildExpr("(linux && amd64) || darwin", (t) => t === "linux" || t === "amd64"), true);
  assert.equal(evaluateGoBuildExpr("!ignore_autogenerated", () => false), true);
  assert.equal(evaluateGoBuildExpr("linux &&", () => true), false);

  const tmpRepo = mkdtempSync(join(tmpdir(), "harness-cmd-wiring-"));
  try {
    const pkgDirs = [
      "server/cmd/server",
      "server/internal/wired",
      "server/internal/wired_alias",
      "server/internal/wired_dot",
      "server/internal/wired_raw",
      "server/internal/wired_go127",
      "server/internal/orphan",
      "server/internal/orphan_it",
      "server/internal/orphan_testonly",
      "server/internal/orphan_win",
      "server/internal/loadtest",
      "server/internal/tools/devcli",
      "server/internal/provider/faulty",
      "server/internal/customhelper",
    ];
    for (const dir of pkgDirs) {
      mkdirSync(join(tmpRepo, dir), { recursive: true });
    }

    writeFileSync(
      join(tmpRepo, "server/cmd/server/main.go"),
      [
        "package main",
        "import (",
        '  // import "github.com/opengent7/opengent/server/internal/orphan"',
        '  /* "github.com/opengent7/opengent/server/internal/orphan" */',
        '  _ "github.com/opengent7/opengent/server/internal/wired"',
        '  wAlias "github.com/opengent7/opengent/server/internal/wired_alias"',
        '  . "github.com/opengent7/opengent/server/internal/wired_dot"',
        "  _ `github.com/opengent7/opengent/server/internal/wired_raw`",
        ")",
        "var _ = wAlias.Value",
        "func main() { UseDot() }",
      ].join("\n"),
    );
    // Compound build tag after a 24-line license header must still be skipped in production Linux wiring.
    const longHeader = Array.from({ length: 24 }, (_, idx) => `// Header line ${idx + 1}`).join("\n");
    writeFileSync(
      join(tmpRepo, "server/cmd/server/it.go"),
      `${longHeader}\n//go:build integration && linux\n\npackage main\nimport _ "github.com/opengent7/opengent/server/internal/orphan_it"\n`,
    );
    // _test.go and _windows.go imports in cmd/server must not mark packages as production-wired.
    writeFileSync(
      join(tmpRepo, "server/cmd/server/main_test.go"),
      'package main\nimport _ "github.com/opengent7/opengent/server/internal/orphan_testonly"\n',
    );
    writeFileSync(
      join(tmpRepo, "server/cmd/server/win_windows.go"),
      'package main\nimport _ "github.com/opengent7/opengent/server/internal/orphan_win"\n',
    );

    writeFileSync(
      join(tmpRepo, "server/go.mod"),
      "module github.com/opengent7/opengent/server\n\ngo 1.26.0\ntoolchain go1.27.4\n",
    );
    writeFileSync(
      join(tmpRepo, "server/cmd/server/go127.go"),
      '//go:build go1.27 && linux\n\npackage main\nimport _ "github.com/opengent7/opengent/server/internal/wired_go127"\n',
    );
    writeFileSync(join(tmpRepo, "server/internal/wired/wired.go"), "package wired\n");
    writeFileSync(join(tmpRepo, "server/internal/wired_alias/wired.go"), "package wired_alias\nconst Value = 1\n");
    writeFileSync(join(tmpRepo, "server/internal/wired_dot/wired.go"), "package wired_dot\nfunc UseDot() {}\n");
    writeFileSync(join(tmpRepo, "server/internal/wired_raw/wired.go"), "package wired_raw\n");
    writeFileSync(join(tmpRepo, "server/internal/wired_go127/wired.go"), "package wired_go127\n");
    writeFileSync(join(tmpRepo, "server/internal/orphan/orphan.go"), "package orphan\n");
    writeFileSync(join(tmpRepo, "server/internal/orphan_it/orphan.go"), "package orphan_it\n");
    writeFileSync(join(tmpRepo, "server/internal/orphan_testonly/orphan.go"), "package orphan_testonly\n");
    writeFileSync(join(tmpRepo, "server/internal/orphan_win/orphan.go"), "package orphan_win\n");
    writeFileSync(join(tmpRepo, "server/internal/loadtest/loadtest.go"), "package loadtest\n");
    writeFileSync(join(tmpRepo, "server/internal/tools/devcli/main.go"), "package main\n");
    writeFileSync(join(tmpRepo, "server/internal/provider/faulty/faulty.go"), "package faulty\n");
    writeFileSync(
      join(tmpRepo, "server/internal/customhelper/doc.go"),
      "// harness:cmd-wiring-exempt\npackage customhelper\n",
    );

    const synthetic = analyzeGoCommandWiring(tmpRepo);
    assert.equal(synthetic.available, true);
    assert.deepEqual(synthetic.unwiredPackages, [
      "internal/loadtest",
      "internal/orphan",
      "internal/orphan_it",
      "internal/orphan_testonly",
      "internal/orphan_win",
    ]);

    const plan = buildPreflightPlan(tmpRepo, ["server/internal/orphan/orphan.go"]);
    const wiringCheck = plan.find((item) => item.id === "go-cmd-wiring-parity");
    assert.ok(wiringCheck);
    const checkRes = wiringCheck.runner(tmpRepo, { env: cleanBaseEnv });
    assert.equal(checkRes.status, "FAIL");
    assert.match(checkRes.reason, /internal\/orphan/);
    assert.match(checkRes.reason, /harness:cmd-wiring-exempt/);
  } finally {
    rmSync(tmpRepo, { recursive: true, force: true });
  }
});

test("computePublishImpact surfaces multi-binary deploy targets for shared service files and skillscan routing", async () => {
  const impact = computePublishImpact(repoRoot, ["server/internal/service/custom_image.go"]);
  assert.equal(impact.available, true);
  assert.ok(impact.platformTargets.includes("server"));
  assert.ok(impact.platformTargets.includes("gateway"));
  assert.equal(impact.needRuntime, false);

  const skillPlan = buildPreflightPlan(repoRoot, [".agents/skills/opengent-harness/SKILL.md"]);
  const goCheck = skillPlan.find((item) => item.id === "go-changed-packages");
  assert.ok(goCheck);
  assert.ok(goCheck.command.includes("./internal/capability/skillscan"));
  assert.equal(
    skillPlan.some((item) => item.id === "go-cmd-wiring-parity"),
    false,
  );
});

test("buildPreflightPlan schedules comment-hygiene (skipping testdata/gen and blocking when TS missing), audit parity, and preCloseoutSuites", async () => {
  const backendOnlyPlan = buildPreflightPlan(repoRoot, [
    "server/internal/service/custom_image.go",
    "server/test/testdata/faket3/main.go",
    "server/internal/http/gen/openapi.gen.go",
    "sdk/go/client.go",
  ]);
  const backendIds = backendOnlyPlan.map((c) => c.id);
  assert.ok(backendIds.includes("admin-web-audit-parity"), `missing admin-web-audit-parity in ${backendIds}`);
  assert.ok(backendIds.includes("comment-hygiene"), `missing comment-hygiene in ${backendIds}`);
  assert.equal(backendIds.includes("admin-web-preflight"), false);

  const auditParity = backendOnlyPlan.find((c) => c.id === "admin-web-audit-parity");
  assert.match(auditParity.command, /admin-web\/scripts\/check-audit-labels\.mjs/);
  const realAuditRes = auditParity.runner(repoRoot, { env: cleanBaseEnv });
  assert.equal(realAuditRes.status, "PASS", `real repo admin-web-audit-parity failed: ${realAuditRes.reason}`);

  // Missing checker or contract file when admin-web/ exists MUST still be planned and MUST FAIL closed (never omitted or NOT RUN).
  const tmpMissingContract = mkdtempSync(join(tmpdir(), "og-audit-missing-contract-"));
  try {
    mkdirSync(join(tmpMissingContract, "admin-web/scripts"), { recursive: true });
    writeFileSync(join(tmpMissingContract, "admin-web/scripts/check-i18n.mjs"), "process.exit(0);\n");
    const missingPlan = buildPreflightPlan(tmpMissingContract, ["server/internal/service/custom_image.go"]);
    const missingAudit = missingPlan.find((c) => c.id === "admin-web-audit-parity");
    assert.ok(missingAudit, "admin-web-audit-parity must not be silently omitted when checker/contract is missing");
    const missingRes = missingAudit.runner(tmpMissingContract, { env: cleanBaseEnv });
    assert.equal(missingRes.status, "FAIL", `missing checker/contract must FAIL closed, got ${JSON.stringify(missingRes)}`);
    assert.match(missingRes.reason, /check-audit-labels\.mjs/);
    assert.match(missingRes.reason, /audit-labels-contract\.mjs/);

    // Even when check-audit-labels.mjs exists, missing audit-labels-contract.mjs must still FAIL closed.
    writeFileSync(join(tmpMissingContract, "admin-web/scripts/check-audit-labels.mjs"), "process.exit(0);\n");
    const missingContractOnlyRes = missingAudit.runner(tmpMissingContract, { env: cleanBaseEnv });
    assert.equal(missingContractOnlyRes.status, "FAIL");
    assert.match(missingContractOnlyRes.reason, /audit-labels-contract\.mjs/);

    // When all 3 pure-Node scripts exist and admin-web/node_modules is absent, runner still executes directly via Node (no pnpm/vitest needed).
    writeFileSync(join(tmpMissingContract, "admin-web/scripts/audit-labels-contract.mjs"), "export {};\n");
    const pureNodeRes = missingAudit.runner(tmpMissingContract, { env: { PATH: "" } });
    assert.equal(pureNodeRes.status, "PASS", `pure-Node audit parity should pass without node_modules or pnpm: ${pureNodeRes.reason}`);
  } finally {
    rmSync(tmpMissingContract, { recursive: true, force: true });
  }

  const commentCheck = backendOnlyPlan.find((c) => c.id === "comment-hygiene");
  assert.match(commentCheck.command, /internal\/service\/custom_image\.go/);
  assert.match(commentCheck.command, /\.\.\/sdk\/go\/client\.go/);
  assert.equal(commentCheck.command.includes("testdata/faket3"), false, "comment-hygiene must skip testdata like make lint");
  assert.equal(commentCheck.command.includes("openapi.gen.go"), false, "comment-hygiene must skip generated Go files");
  assert.equal(commentCheck.runner(repoRoot, { env: { PATH: "" } }).status, "BLOCKED");

  const testdataOnlyPlan = buildPreflightPlan(repoRoot, [
    "server/test/testdata/faket3/main.go",
    "admin-web/dist/assets/app.js",
    "admin-web/playwright-report/index.js",
    "sdk/python/.venv/lib/site.py",
    "sdk/python/opengent/__pycache__/mod.cpython-312.py",
  ]);
  assert.equal(testdataOnlyPlan.some((c) => c.id === "comment-hygiene"), false);

  const tmpMissingTs = mkdtempSync(join(tmpdir(), "og-comment-no-ts-"));
  try {
    mkdirSync(join(tmpMissingTs, "scripts"), { recursive: true });
    mkdirSync(join(tmpMissingTs, "sdk/typescript/src"), { recursive: true });
    mkdirSync(join(tmpMissingTs, "sdk/python/opengent"), { recursive: true });
    writeFileSync(
      join(tmpMissingTs, "scripts/check-comments.mjs"),
      readFileSyncSafe(join(repoRoot, "scripts/check-comments.mjs")),
    );
    writeFileSync(join(tmpMissingTs, "sdk/typescript/src/index.ts"), "export const ok = 1;\n");
    writeFileSync(join(tmpMissingTs, "sdk/python/opengent/mod.py"), "X = 1\n");

    const tsOnlyPlan = buildPreflightPlan(tmpMissingTs, [
      "sdk/typescript/src/index.ts",
      "sdk/typescript/src/deleted.ts",
      "sdk/python/opengent/mod.py",
    ]);
    const tsCommentCheck = tsOnlyPlan.find((c) => c.id === "comment-hygiene");
    assert.ok(tsCommentCheck, "comment-hygiene must still be planned when admin-web/node_modules/typescript is missing");
    assert.equal(tsCommentCheck.command.includes("deleted.ts"), false);
    const tsRes = tsCommentCheck.runner(tmpMissingTs, { env: cleanBaseEnv });
    assert.equal(tsRes.status, "BLOCKED");
    assert.match(tsRes.reason, /admin-web\/node_modules\/typescript missing/);

    writeFileSync(join(tmpMissingTs, "sdk/python/opengent/mod.py"), `# ${"TO" + "DO"}: marker\nX = 1\n`);
    const pyFailRes = tsCommentCheck.runner(tmpMissingTs, { env: cleanBaseEnv });
    assert.equal(pyFailRes.status, "FAIL", "runnable Python comment check must still fail even when TS compiler is missing");
  } finally {
    rmSync(tmpMissingTs, { recursive: true, force: true });
  }

  const bothLayersPlan = buildPreflightPlan(repoRoot, [
    "server/internal/service/custom_image.go",
    "admin-web/src/features/audit/auditResourceLink.ts",
  ]);
  const bothIds = bothLayersPlan.map((c) => c.id);
  assert.ok(bothIds.includes("admin-web-preflight"));
  assert.equal(bothIds.includes("admin-web-audit-parity"), false);

  const preSuites = computePreCloseoutSuites([
    "admin-web/src/features/settings/components/SSOCard.tsx",
    "server/internal/gateway/preview.go",
    "server/internal/lifecycle/controller.go",
    "server/internal/service/runtime_verification.go",
    "server/internal/provider/k8s/cluster.go",
    "server/internal/store/queries/instances.sql",
  ]);
  const preIds = preSuites.map((s) => s.id);
  assert.ok(preIds.includes("pre-closeout-playwright-e2e"));
  assert.ok(preIds.includes("pre-closeout-harness-int-security"));
  assert.ok(preIds.includes("pre-closeout-harness-int-recovery"));
  assert.ok(preIds.includes("pre-closeout-harness-int-runtime"), `missing runtime profile for runtime_verification.go in ${preIds}`);
  assert.ok(preIds.includes("pre-closeout-harness-int-provider"));
  assert.ok(preIds.includes("pre-closeout-go-integration"));

  const broadGoFiles = Array.from({ length: 30 }, (_, idx) => `server/internal/service/f${idx}.go`);
  const broadSuites = computePreCloseoutSuites(broadGoFiles);
  assert.equal(broadSuites.find((s) => s.id === "pre-closeout-go-integration")?.command, "make test-int");
});

test("t3code-fast-check.sh verifies colocated discovery on committed tests, Node 24 MISE_DATA_DIR fallback, outer gitlink union, cap->NOT_RUN, and vp exit 2->FAIL", async () => {
  if (cleanBaseEnv.OG_ISOLATION_CHILD_SENTINEL) {
    appendFileSync(cleanBaseEnv.OG_ISOLATION_CHILD_SENTINEL, "harness-t3-fast-check\n");
  }
  const work = mkdtempSync(join(tmpdir(), "og-t3-fast-check-"));
  try {
    const outerRepo = join(work, "outer");
    const t3Dir = join(outerRepo, "t3code");
    const oldNodeBin = join(work, "node22/bin");
    const miseDir = join(work, "mise");
    const node24Bin = join(miseDir, "installs/node/24.19.0/bin");
    mkdirSync(join(outerRepo, "scripts"), { recursive: true });
    mkdirSync(join(t3Dir, "apps/server/src"), { recursive: true });
    mkdirSync(join(t3Dir, "packages/opengent-sdk/lib"), { recursive: true });
    mkdirSync(oldNodeBin, { recursive: true });
    mkdirSync(node24Bin, { recursive: true });

    writeFileSync(
      join(outerRepo, "scripts/t3code-fast-check.sh"),
      readFileSyncSafe(join(repoRoot, "scripts/t3code-fast-check.sh")),
      { mode: 0o755 },
    );

    writeFileSync(
      join(oldNodeBin, "node"),
      `#!/usr/bin/env bash
if [ "\${1:-}" = "-p" ]; then echo "22"; exit 0; fi
if [ "\${1:-}" = "-v" ]; then echo "v22.0.0"; exit 0; fi
exit 1
`,
      { mode: 0o755 },
    );
    writeFileSync(
      join(node24Bin, "node"),
      `#!/usr/bin/env bash
if [ "\${1:-}" = "-p" ]; then echo "24"; exit 0; fi
if [ "\${1:-}" = "-v" ]; then echo "v24.19.0"; exit 0; fi
exec "${process.execPath}" "$@"
`,
      { mode: 0o755 },
    );

    const gitEnv = {
      ...cleanBaseEnv,
      GIT_AUTHOR_NAME: "test",
      GIT_AUTHOR_EMAIL: "test@example.com",
      GIT_COMMITTER_NAME: "test",
      GIT_COMMITTER_EMAIL: "test@example.com",
    };
    assert.equal((await spawnAsync("git", ["init", "-q"], { cwd: outerRepo, env: gitEnv })).status, 0);
    assert.equal((await spawnAsync("git", ["init", "-q"], { cwd: t3Dir, env: gitEnv })).status, 0);
    writeFileSync(join(t3Dir, "apps/server/src/foo.ts"), "export const x = 1;\n");
    writeFileSync(join(t3Dir, "apps/server/src/foo.test.ts"), "export {};\n");
    writeFileSync(join(t3Dir, "apps/server/src/bar.ts"), "export const y = 1;\n");
    writeFileSync(join(t3Dir, "apps/server/src/bar.test.ts"), "export {};\n");
    assert.equal((await spawnAsync("git", ["add", "."], { cwd: t3Dir, env: gitEnv })).status, 0);
    assert.equal((await spawnAsync("git", ["commit", "-q", "-m", "base"], { cwd: t3Dir, env: gitEnv })).status, 0);
    const baseSha = (await spawnAsync("git", ["rev-parse", "HEAD"], { cwd: t3Dir, env: gitEnv, encoding: "utf8" })).stdout.trim();

    assert.equal((await spawnAsync("git", ["init", "-q"], { cwd: outerRepo, env: gitEnv })).status, 0);
    assert.equal(
      (await spawnAsync("git", ["update-index", "--add", "--cacheinfo", `160000,${baseSha},t3code`], { cwd: outerRepo, env: gitEnv })).status,
      0,
    );
    assert.equal((await spawnAsync("git", ["commit", "-q", "-m", "outer-base"], { cwd: outerRepo, env: gitEnv })).status, 0);
    const outerBaseSha = (await spawnAsync("git", ["rev-parse", "HEAD"], { cwd: outerRepo, env: gitEnv, encoding: "utf8" })).stdout.trim();

    const sysPathOnly = "/usr/bin:/bin";
    const envNode22WithMise24 = {
      ...cleanBaseEnv,
      PATH: `${oldNodeBin}:${sysPathOnly}`,
      HOME: join(work, "empty-home"),
      NVM_DIR: join(work, "empty-nvm"),
      MISE_DATA_DIR: miseDir,
      T3_NODE26_BIN: "",
    };

    // With zero changed files in t3code, exit 3 (NOT_RUN) wins even before checking Node>=24 or vp!
    const cleanNoVp = await spawnAsync("bash", ["scripts/t3code-fast-check.sh"], {
      cwd: outerRepo,
      env: { ...envNode22WithMise24, MISE_DATA_DIR: join(work, "empty-mise") },
      encoding: "utf8",
    });
    assert.equal(cleanNoVp.status, 3, "zero changed files must return NOT_RUN (3) even without Node>=24 or vp");

    // When a checkable t3code file IS targeted/changed and vp is missing, both script and harness preflight return BLOCKED (2).
    const missingVp = await spawnAsync("bash", ["scripts/t3code-fast-check.sh", "--", "apps/server/src/foo.ts"], {
      cwd: outerRepo,
      env: envNode22WithMise24,
      encoding: "utf8",
    });
    assert.equal(missingVp.status, EXIT_BLOCKED);
    assert.match(missingVp.stderr, /missing .*vp/);

    const preflightMissingVp = buildPreflightPlan(outerRepo, ["t3code/apps/server/src/foo.ts"]).find(
      (c) => c.id === "t3code-preflight",
    );
    assert.equal(preflightMissingVp.runner(outerRepo, { env: envNode22WithMise24 }).status, "BLOCKED");

    mkdirSync(join(t3Dir, "node_modules/.bin"), { recursive: true });
    const vpLog = join(work, "vp.log");
    const vpTestEnvLog = join(work, "vp-test-env.log");
    const vpExitFile = join(work, "vp.exit");
    writeFileSync(vpExitFile, "0\n");
    writeFileSync(
      join(t3Dir, "node_modules/.bin/vp"),
      `#!/usr/bin/env bash
line="vp"
for a in "$@"; do
  line="$line [$a]"
done
printf '%s\\n' "$line" >> "${vpLog}"
if [ "\${1:-}" = "test" ]; then
  if [ "\${OPENGENT_REMOTE+set}" = "set" ]; then
    printf 'set:%s\\n' "$OPENGENT_REMOTE" >> "${vpTestEnvLog}"
  else
    printf 'unset\\n' >> "${vpTestEnvLog}"
  fi
fi
exit "$(tr -d '\\n' < "${vpExitFile}")"
`,
      { mode: 0o755 },
    );

    const cleanCheck = buildPreflightPlan(outerRepo, ["t3code"], { baseRef: outerBaseSha }).find(
      (c) => c.id === "t3code-preflight",
    );
    assert.ok(cleanCheck);
    assert.match(cleanCheck.command, new RegExp(`--base ${baseSha}`));
    const cleanRes = cleanCheck.runner(outerRepo, { env: envNode22WithMise24 });
    assert.equal(cleanRes.status, "NOT RUN", `clean gitlink with zero inner changes must report NOT RUN: ${cleanRes.reason}`);

    // Commit an edit ONLY to foo.ts (leaving foo.test.ts untouched in git) + bump outer gitlink on HEAD,
    // and also modify bar.ts in working tree + untracked browser test & SDK build artifact.
    writeFileSync(join(t3Dir, "apps/server/src/foo.ts"), "export const x = 2;\n");
    assert.equal((await spawnAsync("git", ["add", "apps/server/src/foo.ts"], { cwd: t3Dir, env: gitEnv })).status, 0);
    assert.equal((await spawnAsync("git", ["commit", "-q", "-m", "edit-foo"], { cwd: t3Dir, env: gitEnv })).status, 0);
    const newT3Sha = (await spawnAsync("git", ["rev-parse", "HEAD"], { cwd: t3Dir, env: gitEnv, encoding: "utf8" })).stdout.trim();
    assert.equal(
      (await spawnAsync("git", ["update-index", "--cacheinfo", `160000,${newT3Sha},t3code`], { cwd: outerRepo, env: gitEnv })).status,
      0,
    );
    assert.equal((await spawnAsync("git", ["commit", "-q", "-m", "bump-gitlink"], { cwd: outerRepo, env: gitEnv })).status, 0);

    writeFileSync(join(t3Dir, "apps/server/src/bar.ts"), "export const y = 2;\n");
    writeFileSync(join(t3Dir, "apps/server/src/foo.browser.test.ts"), "export {};\n");
    writeFileSync(join(t3Dir, "packages/opengent-sdk/lib/index.js"), "export {};\n");
    // Leading-dash filename at repository root + colocated test must be separated via -- and ./-prefixed for vp.
    writeFileSync(join(t3Dir, "--config=custom.ts"), "export const dash = 1;\n");
    writeFileSync(join(t3Dir, "--config=custom.test.ts"), "export {};\n");

    const explicitDashCheck = buildPreflightPlan(outerRepo, ["t3code/--config=custom.ts"]).find(
      (c) => c.id === "t3code-preflight",
    );
    assert.ok(explicitDashCheck);
    assert.match(explicitDashCheck.command, /-- --config=custom\.ts/);
    assert.equal(explicitDashCheck.runner(outerRepo, { env: envNode22WithMise24 }).status, "PASS");
    const dashOnlyLog = readFileSyncSafe(vpLog);
    assert.match(dashOnlyLog, /^vp \[fmt\] \[--check\] \[\.\/--config=custom\.ts\]$/m);
    assert.match(dashOnlyLog, /^vp \[lint\] \[\.\/--config=custom\.ts\]$/m);
    assert.match(dashOnlyLog, /^vp \[test\] \[run\] (?:\[--maxWorkers=\d+\] )?\[\.\/--config=custom\.test\.ts\]$/m);
    writeFileSync(vpLog, "");

    const mixedCheck = buildPreflightPlan(outerRepo, ["t3code"], { baseRef: outerBaseSha }).find(
      (c) => c.id === "t3code-preflight",
    );
    const mixedRes = mixedCheck.runner(outerRepo, { env: envNode22WithMise24 });
    assert.equal(mixedRes.status, "PASS", `expected PASS on committed + dirty union: ${mixedRes.reason}`);
    const logged = readFileSyncSafe(vpLog);
    assert.match(logged, /^vp \[fmt\] \[--check\].*\[\.\/--config=custom\.ts\]/m);
    assert.match(logged, /^vp \[fmt\] \[--check\].*\[\.\/apps\/server\/src\/foo\.ts\]/m);
    assert.match(logged, /^vp \[fmt\] \[--check\].*\[\.\/apps\/server\/src\/bar\.ts\]/m);
    assert.match(logged, /^vp \[test\] \[run\].*\[\.\/apps\/server\/src\/foo\.test\.ts\]/m, "unchanged colocated foo.test.ts must be discovered");
    assert.match(logged, /^vp \[test\] \[run\].*\[\.\/apps\/server\/src\/bar\.test\.ts\]/m, "unchanged colocated bar.test.ts must be discovered");
    assert.equal(/^vp \[test\] \[run\].*foo\.browser\.test\.ts/m.test(logged), false);
    assert.equal(logged.includes("opengent-sdk/lib/index.js"), false);

    // vp exiting 2 must map to FAIL (exit 1 from t3code-fast-check.sh), never BLOCKED.
    writeFileSync(vpExitFile, "2\n");
    const vpExit2Res = mixedCheck.runner(outerRepo, { env: envNode22WithMise24 });
    assert.equal(vpExit2Res.status, "FAIL", "vp failure exiting 2 must map to FAIL, not BLOCKED");
    writeFileSync(vpExitFile, "0\n");

    // When @effect/tsgo is installed, lint dispatches through effect-tsgo.cjs with NODE_PATH unset,
    // dry-run reports effect-tsgo without invoking tools, non-zero exit (2) maps to FAIL stopping tests,
    // and tests run with OPENGENT_REMOTE unset.
    mkdirSync(join(t3Dir, "node_modules/@effect/tsgo/dist"), { recursive: true });
    const tsgoLog = join(work, "tsgo.log");
    const tsgoExitFile = join(work, "tsgo.exit");
    writeFileSync(tsgoExitFile, "0\n");
    writeFileSync(
      join(t3Dir, "node_modules/@effect/tsgo/dist/effect-tsgo.cjs"),
      `const fs = require("node:fs");
fs.appendFileSync(${JSON.stringify(tsgoLog)}, JSON.stringify({ nodePath: process.env.NODE_PATH ?? null, argv: process.argv.slice(2) }) + "\\n");
process.exit(Number(fs.readFileSync(${JSON.stringify(tsgoExitFile)}, "utf8").trim()));
`,
    );
    writeFileSync(
      join(node24Bin, "node"),
      `#!/usr/bin/env bash
if [ "\${1:-}" = "-p" ]; then echo "24"; exit 0; fi
if [ "\${1:-}" = "-v" ]; then echo "v24.19.0"; exit 0; fi
exec ${JSON.stringify(process.execPath)} "$@"
`,
      { mode: 0o755 },
    );
    const tsgoEnv = { ...envNode22WithMise24, NODE_PATH: "/stale/main-checkout", OPENGENT_REMOTE: "1" };
    writeFileSync(vpLog, "");
    writeFileSync(vpTestEnvLog, "");
    writeFileSync(tsgoLog, "");
    const tsgoDryRun = await spawnAsync("bash", ["scripts/t3code-fast-check.sh", "--dry-run", "--", "--config=custom.ts"], {
      cwd: outerRepo,
      env: tsgoEnv,
      encoding: "utf8",
    });
    assert.equal(tsgoDryRun.status, 0, `dry-run with effect-tsgo must exit 0: ${tsgoDryRun.stderr}`);
    assert.match(tsgoDryRun.stdout, /\[dry-run\] effect-tsgo vp lint --no-error-on-unmatched-pattern \.\/--config=custom\.ts/);
    assert.equal(readFileSyncSafe(tsgoLog), "", "dry-run must not invoke effect-tsgo.cjs");
    assert.equal(readFileSyncSafe(vpLog), "", "dry-run must not invoke vp");

    const tsgoRes = explicitDashCheck.runner(outerRepo, { env: tsgoEnv });
    assert.equal(tsgoRes.status, "PASS", `expected PASS with effect-tsgo lint wrapper: ${tsgoRes.reason}`);
    const tsgoEntry = JSON.parse(readFileSyncSafe(tsgoLog).trim());
    assert.equal(tsgoEntry.nodePath, null, "NODE_PATH must be cleared for effect-tsgo lint");
    assert.deepEqual(tsgoEntry.argv, ["vp", "lint", "--no-error-on-unmatched-pattern", "./--config=custom.ts"]);
    const tsgoVpLog = readFileSyncSafe(vpLog);
    assert.equal(tsgoVpLog.includes("vp [lint]"), false, "plain vp lint must not run when effect-tsgo is present");
    assert.match(tsgoVpLog, /^vp \[test\] \[run\] (?:--maxWorkers=\d+ |\[--maxWorkers=\d+\] )?\[\.\/--config=custom\.test\.ts\]$/m, "colocated test must execute");
    assert.equal(readFileSyncSafe(vpTestEnvLog).trim(), "unset", "OPENGENT_REMOTE must be unset during vp test run");

    writeFileSync(vpLog, "");
    writeFileSync(tsgoExitFile, "2\n");
    const tsgoExit2Res = explicitDashCheck.runner(outerRepo, { env: tsgoEnv });
    assert.equal(tsgoExit2Res.status, "FAIL", "effect-tsgo lint exiting 2 must map to FAIL, not BLOCKED");
    // In serial fail-fast opt-out mode, test step must still short-circuit after effect-tsgo lint fails.
    writeFileSync(vpLog, "");
    const tsgoSerialRes = explicitDashCheck.runner(outerRepo, { env: { ...tsgoEnv, T3_FAST_CHECK_SERIAL: "1" } });
    assert.equal(tsgoSerialRes.status, "FAIL", "effect-tsgo lint exiting 2 in serial mode must map to FAIL, not BLOCKED");
    assert.equal(readFileSyncSafe(vpLog).includes("vp [test]"), false, "test step must not run after effect-tsgo lint fails in serial mode");
    rmSync(join(t3Dir, "node_modules/@effect"), { recursive: true, force: true });

    // Signal cleanup on INT, TERM, HUP in parallel t3code-fast-check.sh must terminate descendant processes.
    const hangPidFile = join(work, "vp-hang-descendant.pid");
    const origVp = readFileSyncSafe(join(t3Dir, "node_modules/.bin/vp"));
    writeFileSync(
      join(t3Dir, "node_modules/.bin/vp"),
      `#!/usr/bin/env bash
if [ "\${1:-}" = "test" ]; then
  sleep 30 &
  printf '%s\n' "$!" > "${hangPidFile}.tmp"
  mv "${hangPidFile}.tmp" "${hangPidFile}"
  wait
  exit 0
fi
exit 0
`,
      { mode: 0o755 },
    );
    const readValidPid = (filePath) => {
      if (!existsSync(filePath)) return null;
      const raw = readFileSyncSafe(filePath).trim();
      if (!/^[1-9][0-9]*$/.test(raw)) return null;
      const pid = Number(raw);
      return Number.isSafeInteger(pid) && pid > 1 ? pid : null;
    };
    const expectedCodes = { SIGINT: 130, SIGTERM: 143, SIGHUP: 129 };
    for (const sig of ["SIGINT", "SIGTERM", "SIGHUP"]) {
      rmSync(hangPidFile, { force: true });
      const child = spawn("bash", ["scripts/t3code-fast-check.sh", "--", "--config=custom.ts"], {
        cwd: outerRepo,
        env: envNode22WithMise24,
        stdio: "ignore",
      });
      let descPid = null;
      try {
        const deadline = Date.now() + 5000;
        while (Date.now() < deadline) {
          descPid = readValidPid(hangPidFile);
          if (descPid !== null) break;
          await new Promise((r) => setTimeout(r, 30));
        }
        assert.ok(descPid !== null, `${sig}: valid descendant pid (>1) was not written`);
        const killStarted = Date.now();
        child.kill(sig);
        const closed = await new Promise((resolve) => {
          const timer = setTimeout(() => resolve({ timedOut: true, code: null, signal: null }), 5000);
          child.once("close", (code, signal) => {
            clearTimeout(timer);
            resolve({ timedOut: false, code, signal });
          });
        });
        assert.equal(closed.timedOut, false, `${sig}: parent did not terminate within 5s`);
        assert.ok(Date.now() - killStarted < 5000, `${sig}: termination took too long`);
        assert.ok(
          closed.signal === sig || closed.code === expectedCodes[sig],
          `${sig}: unexpected exit status code=${closed.code} signal=${closed.signal}`,
        );
        await new Promise((r) => setTimeout(r, 80));
        let alive = true;
        try {
          process.kill(descPid, 0);
        } catch {
          alive = false;
        }
        assert.equal(alive, false, `${sig}: t3code-fast-check descendant pid ${descPid} survived signal`);
      } finally {
        if (child.exitCode === null && child.signalCode === null) {
          try { child.kill("SIGKILL"); } catch {}
        }
        const finalDescPid = descPid ?? readValidPid(hangPidFile);
        if (finalDescPid !== null) {
          try { process.kill(finalDescPid, "SIGKILL"); } catch {}
        }
      }
    }
    writeFileSync(join(t3Dir, "node_modules/.bin/vp"), origVp, { mode: 0o755 });

    // > 50 changed files must return exit 3 -> NOT RUN, never false PASS.
    for (let i = 0; i < 51; i++) {
      writeFileSync(join(t3Dir, `apps/server/src/extra_${i}.ts`), `export const v${i} = ${i};\n`);
    }
    const overCapRes = mixedCheck.runner(outerRepo, { env: envNode22WithMise24 });
    assert.equal(overCapRes.status, "NOT RUN", ">50 files must report NOT RUN rather than false PASS");
    assert.match(overCapRes.reason, /exceed fast single-shot cap/);

    // NVM_DIR Node 24 fallback when MISE_DATA_DIR is absent, plus unavailable base SHA / broken git tree -> BLOCKED (exit 2).
    const nvmDir = join(work, "nvm");
    const nvmNode24Bin = join(nvmDir, "versions/node/v24.20.0/bin");
    mkdirSync(nvmNode24Bin, { recursive: true });
    writeFileSync(join(nvmNode24Bin, "node"), readFileSyncSafe(join(node24Bin, "node")), { mode: 0o755 });
    const envNode22WithNvm24 = {
      ...cleanBaseEnv,
      PATH: `${oldNodeBin}:${sysPathOnly}`,
      HOME: join(work, "empty-home"),
      NVM_DIR: nvmDir,
      MISE_DATA_DIR: join(work, "empty-mise"),
      T3_NODE26_BIN: "",
    };
    const explicitRunNvm = await spawnAsync("bash", ["scripts/t3code-fast-check.sh", "apps/server/src/foo.ts"], {
      cwd: outerRepo,
      env: envNode22WithNvm24,
      encoding: "utf8",
    });
    assert.equal(explicitRunNvm.status, EXIT_PASS, `expected NVM_DIR Node 24 fallback to succeed: ${explicitRunNvm.stderr}`);

    const badBaseRun = await spawnAsync("bash", ["scripts/t3code-fast-check.sh", "--base", "deadbeefdeadbeefdeadbeefdeadbeefdeadbeef"], {
      cwd: outerRepo,
      env: envNode22WithNvm24,
      encoding: "utf8",
    });
    assert.equal(badBaseRun.status, EXIT_BLOCKED, "unavailable base commit must return BLOCKED (exit 2)");

    const traversalRun = await spawnAsync("bash", ["scripts/t3code-fast-check.sh", "--", "../outside.ts"], {
      cwd: outerRepo,
      env: envNode22WithNvm24,
      encoding: "utf8",
    });
    assert.equal(traversalRun.status, EXIT_BLOCKED, "parent-traversal explicit file path must return BLOCKED (exit 2)");

    const dashBaseRun = await spawnAsync("bash", ["scripts/t3code-fast-check.sh", "--base", "--output=/tmp/nope"], {
      cwd: outerRepo,
      env: envNode22WithNvm24,
      encoding: "utf8",
    });
    assert.equal(dashBaseRun.status, EXIT_BLOCKED, "leading-dash --base value must return BLOCKED (exit 2)");

    // Physical symlink confinement under canonical T3_DIR across explicit, discovered, and colocated test paths.
    if (process.platform !== "win32") {
      const outsideSymDir = join(work, "outside-symlink-target");
      const t3SymRepo = join(work, "t3-symlink-repo");
      const symVpLog = join(work, "vp-symlink.log");
      mkdirSync(outsideSymDir, { recursive: true });
      mkdirSync(join(t3SymRepo, "src"), { recursive: true });
      mkdirSync(join(t3SymRepo, "node_modules/.bin"), { recursive: true });
      writeFileSync(join(outsideSymDir, "outside.ts"), "export const out = 1;\n");
      writeFileSync(join(outsideSymDir, "outside.test.ts"), "export {};\n");
      writeFileSync(
        join(t3SymRepo, "node_modules/.bin/vp"),
        `#!/usr/bin/env bash
echo "vp $*" >> "${symVpLog}"
exit 0
`,
        { mode: 0o755 },
      );
      assert.equal((await spawnAsync("git", ["init", "-q"], { cwd: t3SymRepo, env: gitEnv })).status, 0);
      writeFileSync(join(t3SymRepo, "src/inside.ts"), "export const inside = 1;\n");
      writeFileSync(join(t3SymRepo, "src/inside.test.ts"), "export {};\n");
      assert.equal((await spawnAsync("git", ["add", "."], { cwd: t3SymRepo, env: gitEnv })).status, 0);
      assert.equal((await spawnAsync("git", ["commit", "-q", "-m", "sym-init"], { cwd: t3SymRepo, env: gitEnv })).status, 0);

      // Internal symlink staying within T3_DIR is permitted.
      symlinkSync("./inside.ts", join(t3SymRepo, "src/internal_alias.ts"));
      const internalSymOk = await spawnAsync(
        "bash",
        ["scripts/t3code-fast-check.sh", "--t3-dir", t3SymRepo, "--", "src/internal_alias.ts"],
        { cwd: outerRepo, env: envNode22WithNvm24, encoding: "utf8" },
      );
      assert.equal(internalSymOk.status, EXIT_PASS, `internal symlink inside T3_DIR should pass: ${internalSymOk.stderr}`);
      rmSync(join(t3SymRepo, "src/internal_alias.ts"), { force: true });
      writeFileSync(symVpLog, "");

      // (a) Explicit path traversing a directory symlink pointing outside T3_DIR -> BLOCKED (2), zero vp invocations.
      symlinkSync(outsideSymDir, join(t3SymRepo, "linked"));
      const explicitDirSymEsc = await spawnAsync(
        "bash",
        ["scripts/t3code-fast-check.sh", "--t3-dir", t3SymRepo, "--", "linked/outside.test.ts"],
        { cwd: outerRepo, env: envNode22WithNvm24, encoding: "utf8" },
      );
      assert.equal(explicitDirSymEsc.status, EXIT_BLOCKED);
      assert.match(explicitDirSymEsc.stderr, /escaping .* via symlink/);
      assert.equal(readFileSync(symVpLog, "utf8"), "", "vp must not execute when explicit symlink escapes T3_DIR");
      rmSync(join(t3SymRepo, "linked"), { force: true });

      // (b) Git-discovered untracked file symlink pointing outside T3_DIR -> BLOCKED (2), zero vp invocations.
      symlinkSync(join(outsideSymDir, "outside.ts"), join(t3SymRepo, "src/discovered_escape.ts"));
      const discoveredSymEsc = await spawnAsync(
        "bash",
        ["scripts/t3code-fast-check.sh", "--t3-dir", t3SymRepo],
        { cwd: outerRepo, env: envNode22WithNvm24, encoding: "utf8" },
      );
      assert.equal(discoveredSymEsc.status, EXIT_BLOCKED);
      assert.match(discoveredSymEsc.stderr, /escaping .* via symlink/);
      assert.equal(readFileSync(symVpLog, "utf8"), "", "vp must not execute when discovered symlink escapes T3_DIR");
      rmSync(join(t3SymRepo, "src/discovered_escape.ts"), { force: true });

      // (c) Colocated .test.ts symlink escaping T3_DIR when checking an in-repo .ts file -> BLOCKED (2), zero vp invocations.
      rmSync(join(t3SymRepo, "src/inside.test.ts"), { force: true });
      symlinkSync(join(outsideSymDir, "outside.test.ts"), join(t3SymRepo, "src/inside.test.ts"));
      const colocatedSymEsc = await spawnAsync(
        "bash",
        ["scripts/t3code-fast-check.sh", "--t3-dir", t3SymRepo, "--", "src/inside.ts"],
        { cwd: outerRepo, env: envNode22WithNvm24, encoding: "utf8" },
      );
      assert.equal(colocatedSymEsc.status, EXIT_BLOCKED);
      assert.match(colocatedSymEsc.stderr, /escaping .* via symlink/);
      assert.equal(readFileSync(symVpLog, "utf8"), "", "vp must not execute when colocated test symlink escapes T3_DIR");
      rmSync(join(t3SymRepo, "src/inside.test.ts"), { force: true });
      writeFileSync(join(t3SymRepo, "src/inside.test.ts"), "export {};\n");

      // (d) Trailing-LF symlink hop chain (a.ts -> "./decoy\n" -> outside, while "./decoy" is a safe in-repo file)
      // must preserve exact readlink bytes and return BLOCKED (2) with zero vp invocations across explicit, discovered, and colocated modes!
      writeFileSync(join(t3SymRepo, "src/decoy"), "export const safeDecoy = 1;\n");
      assert.equal((await spawnAsync("git", ["add", "src/decoy", "src/inside.test.ts"], { cwd: t3SymRepo, env: gitEnv })).status, 0);
      assert.equal((await spawnAsync("git", ["commit", "-q", "-m", "add-decoy"], { cwd: t3SymRepo, env: gitEnv })).status, 0);

      const lfHopName = "decoy\n";
      symlinkSync(join(outsideSymDir, "outside.ts"), join(t3SymRepo, "src", lfHopName));
      symlinkSync(`./${lfHopName}`, join(t3SymRepo, "src/lf_chain.ts"));

      const explicitLfEsc = await spawnAsync(
        "bash",
        ["scripts/t3code-fast-check.sh", "--t3-dir", t3SymRepo, "--", "src/lf_chain.ts"],
        { cwd: outerRepo, env: envNode22WithNvm24, encoding: "utf8" },
      );
      assert.equal(explicitLfEsc.status, EXIT_BLOCKED, "explicit trailing-LF symlink chain must return BLOCKED (2)");
      assert.match(explicitLfEsc.stderr, /escaping .* via symlink/);
      assert.equal(readFileSync(symVpLog, "utf8"), "", "vp must not execute on explicit trailing-LF symlink escape");

      const discoveredLfEsc = await spawnAsync(
        "bash",
        ["scripts/t3code-fast-check.sh", "--t3-dir", t3SymRepo],
        { cwd: outerRepo, env: envNode22WithNvm24, encoding: "utf8" },
      );
      assert.equal(discoveredLfEsc.status, EXIT_BLOCKED, "discovered trailing-LF symlink chain must return BLOCKED (2)");
      assert.equal(readFileSync(symVpLog, "utf8"), "");
      rmSync(join(t3SymRepo, "src/lf_chain.ts"), { force: true });

      writeFileSync(join(t3SymRepo, "src/lf_coloc.ts"), "export const c = 1;\n");
      symlinkSync(`./${lfHopName}`, join(t3SymRepo, "src/lf_coloc.test.ts"));
      const colocatedLfEsc = await spawnAsync(
        "bash",
        ["scripts/t3code-fast-check.sh", "--t3-dir", t3SymRepo, "--", "src/lf_coloc.ts"],
        { cwd: outerRepo, env: envNode22WithNvm24, encoding: "utf8" },
      );
      assert.equal(colocatedLfEsc.status, EXIT_BLOCKED, "colocated trailing-LF symlink chain must return BLOCKED (2)");
      assert.equal(readFileSync(symVpLog, "utf8"), "");
      rmSync(join(t3SymRepo, "src/lf_coloc.ts"), { force: true });
      rmSync(join(t3SymRepo, "src/lf_coloc.test.ts"), { force: true });
      rmSync(join(t3SymRepo, "src", lfHopName), { force: true });

      // (e) Git type-change (--diff-filter=ACMRT) discovery:
      // replacing a tracked regular file with an external symlink (working tree, staged, and committed, including mixed diff) -> BLOCKED (2);
      // replacing a tracked internal symlink with a regular file -> discovered and checked by vp (PASS 0).
      writeFileSync(join(t3SymRepo, "src/other_runnable.ts"), "export const run = 1;\n");
      symlinkSync("./inside.ts", join(t3SymRepo, "src/sym_to_reg.ts"));
      assert.equal((await spawnAsync("git", ["add", "."], { cwd: t3SymRepo, env: gitEnv })).status, 0);
      assert.equal((await spawnAsync("git", ["commit", "-q", "-m", "before-typechange"], { cwd: t3SymRepo, env: gitEnv })).status, 0);
      const beforeTypechangeSha = (await spawnAsync("git", ["rev-parse", "HEAD"], {
        cwd: t3SymRepo,
        env: gitEnv,
        encoding: "utf8",
      })).stdout.trim();

      // Working-tree typechange (regular -> external symlink) + mixed edit to other_runnable.ts -> BLOCKED (2), zero vp calls.
      rmSync(join(t3SymRepo, "src/inside.ts"), { force: true });
      symlinkSync(join(outsideSymDir, "outside.ts"), join(t3SymRepo, "src/inside.ts"));
      writeFileSync(join(t3SymRepo, "src/other_runnable.ts"), "export const run = 2;\n");
      const wtTypechangeEsc = await spawnAsync("bash", ["scripts/t3code-fast-check.sh", "--t3-dir", t3SymRepo], {
        cwd: outerRepo,
        env: envNode22WithNvm24,
        encoding: "utf8",
      });
      assert.equal(wtTypechangeEsc.status, EXIT_BLOCKED, "working-tree regular->symlink escape must return BLOCKED (2)");
      assert.equal(readFileSync(symVpLog, "utf8"), "");

      // Staged (--cached) and committed (--base) regular->symlink typechange -> BLOCKED (2), zero vp calls.
      assert.equal((await spawnAsync("git", ["add", "src/inside.ts", "src/other_runnable.ts"], { cwd: t3SymRepo, env: gitEnv })).status, 0);
      const stagedTypechangeEsc = await spawnAsync("bash", ["scripts/t3code-fast-check.sh", "--t3-dir", t3SymRepo], {
        cwd: outerRepo,
        env: envNode22WithNvm24,
        encoding: "utf8",
      });
      assert.equal(stagedTypechangeEsc.status, EXIT_BLOCKED, "staged regular->symlink escape must return BLOCKED (2)");
      assert.equal(readFileSync(symVpLog, "utf8"), "");

      assert.equal((await spawnAsync("git", ["commit", "-q", "-m", "commit-typechange"], { cwd: t3SymRepo, env: gitEnv })).status, 0);
      const committedTypechangeEsc = await spawnAsync(
        "bash",
        ["scripts/t3code-fast-check.sh", "--t3-dir", t3SymRepo, "--base", beforeTypechangeSha],
        { cwd: outerRepo, env: envNode22WithNvm24, encoding: "utf8" },
      );
      assert.equal(committedTypechangeEsc.status, EXIT_BLOCKED, "committed regular->symlink escape must return BLOCKED (2)");
      assert.equal(readFileSync(symVpLog, "utf8"), "");

      // Restore inside.ts and test symlink -> regular file transition (T status) -> PASS (0) and checked by vp!
      assert.equal((await spawnAsync("git", ["reset", "--hard", "-q", beforeTypechangeSha], { cwd: t3SymRepo, env: gitEnv })).status, 0);
      rmSync(join(t3SymRepo, "src/sym_to_reg.ts"), { force: true });
      writeFileSync(join(t3SymRepo, "src/sym_to_reg.ts"), "export const nowRegular = 1;\n");
      const symToRegOk = await spawnAsync("bash", ["scripts/t3code-fast-check.sh", "--t3-dir", t3SymRepo], {
        cwd: outerRepo,
        env: envNode22WithNvm24,
        encoding: "utf8",
      });
      assert.equal(symToRegOk.status, EXIT_PASS, `symlink->regular transition should pass: ${symToRegOk.stderr}`);
      assert.match(readFileSync(symVpLog, "utf8"), /\.\/src\/sym_to_reg\.ts/);
    }

    const nonGitDir = join(work, "not-a-git-repo");
    mkdirSync(join(nonGitDir, "node_modules/.bin"), { recursive: true });
    writeFileSync(join(nonGitDir, "node_modules/.bin/vp"), "#!/usr/bin/env bash\nexit 0\n", { mode: 0o755 });
    const nonGitRun = await spawnAsync("bash", ["scripts/t3code-fast-check.sh", "--t3-dir", nonGitDir], {
      cwd: outerRepo,
      env: envNode22WithNvm24,
      encoding: "utf8",
    });
    assert.equal(nonGitRun.status, EXIT_BLOCKED, "failed git worktree discovery must return BLOCKED (exit 2)");

    // Three-dot diff (--base <aheadBaseSha>) when main bumped t3code after branch cut:
    // only developer-branch changes since merge-base must be collected (never upstream-only files on aheadBaseSha),
    // and unrelated history without a merge-base must return BLOCKED (exit 2).
    const t3Diverged = join(work, "t3-diverged");
    const divergedVpLog = join(work, "vp-diverged.log");
    mkdirSync(join(t3Diverged, "apps/server/src"), { recursive: true });
    mkdirSync(join(t3Diverged, "node_modules/.bin"), { recursive: true });
    writeFileSync(
      join(t3Diverged, "node_modules/.bin/vp"),
      `#!/usr/bin/env bash
line="vp"
for a in "$@"; do line="$line [$a]"; done
printf '%s\\n' "$line" >> "${divergedVpLog}"
exit 0
`,
      { mode: 0o755 },
    );
    assert.equal((await spawnAsync("git", ["init", "-q"], { cwd: t3Diverged, env: gitEnv })).status, 0);
    writeFileSync(join(t3Diverged, "apps/server/src/dev_only.ts"), "export const dev = 1;\n");
    writeFileSync(join(t3Diverged, "apps/server/src/dev_only.test.ts"), "export {};\n");
    writeFileSync(join(t3Diverged, "apps/server/src/shared.ts"), "export const shared = 1;\n");
    assert.equal((await spawnAsync("git", ["add", "."], { cwd: t3Diverged, env: gitEnv })).status, 0);
    assert.equal((await spawnAsync("git", ["commit", "-q", "-m", "common-base"], { cwd: t3Diverged, env: gitEnv })).status, 0);
    const commonBaseSha = (await spawnAsync("git", ["rev-parse", "HEAD"], { cwd: t3Diverged, env: gitEnv, encoding: "utf8" })).stdout.trim();

    for (const idx of [1, 2, 3]) {
      writeFileSync(join(t3Diverged, `apps/server/src/upstream_${idx}.ts`), `export const up${idx} = ${idx};\n`);
    }
    assert.equal((await spawnAsync("git", ["add", "."], { cwd: t3Diverged, env: gitEnv })).status, 0);
    assert.equal((await spawnAsync("git", ["commit", "-q", "-m", "upstream-sync-ahead"], { cwd: t3Diverged, env: gitEnv })).status, 0);
    const aheadBaseSha = (await spawnAsync("git", ["rev-parse", "HEAD"], { cwd: t3Diverged, env: gitEnv, encoding: "utf8" })).stdout.trim();

    assert.equal((await spawnAsync("git", ["checkout", "-q", "-b", "dev-branch", commonBaseSha], { cwd: t3Diverged, env: gitEnv })).status, 0);
    writeFileSync(join(t3Diverged, "apps/server/src/dev_only.ts"), "export const dev = 2;\n");
    assert.equal((await spawnAsync("git", ["add", "apps/server/src/dev_only.ts"], { cwd: t3Diverged, env: gitEnv })).status, 0);
    assert.equal((await spawnAsync("git", ["commit", "-q", "-m", "dev-edit"], { cwd: t3Diverged, env: gitEnv })).status, 0);

    const aheadBaseRun = await spawnAsync(
      "bash",
      ["scripts/t3code-fast-check.sh", "--t3-dir", t3Diverged, "--base", aheadBaseSha],
      { cwd: outerRepo, env: envNode22WithNvm24, encoding: "utf8" },
    );
    assert.equal(aheadBaseRun.status, EXIT_PASS, `expected three-dot diff against ahead base to pass: ${aheadBaseRun.stderr}`);
    const divergedLogged = readFileSyncSafe(divergedVpLog);
    assert.match(divergedLogged, /^vp \[fmt\] \[--check\] \[\.\/apps\/server\/src\/dev_only\.ts\]$/m);
    assert.match(divergedLogged, /^vp \[lint\] \[\.\/apps\/server\/src\/dev_only\.ts\]$/m);
    assert.match(divergedLogged, /^vp \[test\] \[run\] (?:\[--maxWorkers=\d+\] )?\[\.\/apps\/server\/src\/dev_only\.test\.ts\]$/m);
    assert.equal(divergedLogged.includes("upstream_"), false, `three-dot diff must exclude base-only files:\n${divergedLogged}`);

    // Unrelated orphan history without a merge-base must fail closed as BLOCKED (exit 2).
    assert.equal((await spawnAsync("git", ["checkout", "-q", "--orphan", "unrelated-root"], { cwd: t3Diverged, env: gitEnv })).status, 0);
    assert.equal((await spawnAsync("git", ["rm", "-rf", "-q", "."], { cwd: t3Diverged, env: gitEnv })).status, 0);
    writeFileSync(join(t3Diverged, "orphan.ts"), "export const o = 1;\n");
    assert.equal((await spawnAsync("git", ["add", "orphan.ts"], { cwd: t3Diverged, env: gitEnv })).status, 0);
    assert.equal((await spawnAsync("git", ["commit", "-q", "-m", "orphan-commit"], { cwd: t3Diverged, env: gitEnv })).status, 0);
    const noMergeBaseRun = await spawnAsync(
      "bash",
      ["scripts/t3code-fast-check.sh", "--t3-dir", t3Diverged, "--base", aheadBaseSha],
      { cwd: outerRepo, env: envNode22WithNvm24, encoding: "utf8" },
    );
    assert.equal(noMergeBaseRun.status, EXIT_BLOCKED, "missing merge-base must return BLOCKED (exit 2)");
    assert.match(noMergeBaseRun.stderr, /cannot resolve merge-base/);
  } finally {
    rmSync(work, { recursive: true, force: true });
  }
});

test("runPreflightAsync and t3code-fast-check.sh propagate git discovery failures as BLOCKED (exit 2) while supporting unborn repos", async () => {
  const work = mkdtempSync(join(tmpdir(), "og-git-discovery-"));
  try {
    const nonGitDir = join(work, "not-a-repo");
    mkdirSync(nonGitDir, { recursive: true });
    const outsideGitRes = await runPreflightAsync(nonGitDir);
    assert.equal(outsideGitRes.status, "BLOCKED");
    assert.equal(outsideGitRes.exitCode, EXIT_BLOCKED);
    assert.match(outsideGitRes.reason, /git working tree discovery failed/);

    const realGit = (await spawnAsync("which", ["git"], { encoding: "utf8" })).stdout.trim();
    assert.ok(realGit, "real git binary required for test");

    const outerRepo = join(work, "outer");
    const t3Dir = join(outerRepo, "t3code");
    const mockGitBin = join(work, "mock-git-bin");
    mkdirSync(join(outerRepo, "scripts"), { recursive: true });
    mkdirSync(join(t3Dir, "src"), { recursive: true });
    mkdirSync(join(t3Dir, "node_modules/.bin"), { recursive: true });
    mkdirSync(mockGitBin, { recursive: true });

    writeFileSync(
      join(outerRepo, "scripts/t3code-fast-check.sh"),
      readFileSyncSafe(join(repoRoot, "scripts/t3code-fast-check.sh")),
      { mode: 0o755 },
    );
    writeFileSync(join(t3Dir, "node_modules/.bin/vp"), "#!/usr/bin/env bash\nexit 0\n", { mode: 0o755 });

    const gitEnv = {
      ...cleanBaseEnv,
      GIT_AUTHOR_NAME: "test",
      GIT_AUTHOR_EMAIL: "test@example.com",
      GIT_COMMITTER_NAME: "test",
      GIT_COMMITTER_EMAIL: "test@example.com",
    };

    // Unborn t3code repository (symbolic HEAD, zero commits) with untracked TS files must succeed.
    assert.equal((await spawnAsync(realGit, ["init", "-q"], { cwd: t3Dir, env: gitEnv })).status, 0);
    writeFileSync(join(t3Dir, "src/unborn.ts"), "export const u = 1;\n");
    writeFileSync(join(t3Dir, "src/unborn.test.ts"), "export {};\n");
    const unbornRun = await spawnAsync("bash", ["scripts/t3code-fast-check.sh", "--t3-dir", t3Dir], {
      cwd: outerRepo,
      env: cleanBaseEnv,
      encoding: "utf8",
    });
    assert.equal(unbornRun.status, EXIT_PASS, `unborn git repo with untracked files should pass: ${unbornRun.stderr}`);

    // Now commit inside t3code and outerRepo to exercise failed diff, ls-files, ls-tree, and corrupt HEAD.
    assert.equal((await spawnAsync(realGit, ["add", "."], { cwd: t3Dir, env: gitEnv })).status, 0);
    assert.equal((await spawnAsync(realGit, ["commit", "-q", "-m", "t3-init"], { cwd: t3Dir, env: gitEnv })).status, 0);
    const t3Sha1 = (await spawnAsync(realGit, ["rev-parse", "HEAD"], { cwd: t3Dir, env: gitEnv, encoding: "utf8" })).stdout.trim();

    assert.equal((await spawnAsync(realGit, ["init", "-q"], { cwd: outerRepo, env: gitEnv })).status, 0);
    assert.equal(
      (await spawnAsync(realGit, ["update-index", "--add", "--cacheinfo", `160000,${t3Sha1},t3code`], { cwd: outerRepo, env: gitEnv })).status,
      0,
    );
    assert.equal((await spawnAsync(realGit, ["commit", "-q", "-m", "outer-1"], { cwd: outerRepo, env: gitEnv })).status, 0);
    const outerSha1 = (await spawnAsync(realGit, ["rev-parse", "HEAD"], { cwd: outerRepo, env: gitEnv, encoding: "utf8" })).stdout.trim();

    writeFileSync(join(t3Dir, "src/unborn.ts"), "export const u = 2;\n");
    assert.equal((await spawnAsync(realGit, ["add", "."], { cwd: t3Dir, env: gitEnv })).status, 0);
    assert.equal((await spawnAsync(realGit, ["commit", "-q", "-m", "t3-2"], { cwd: t3Dir, env: gitEnv })).status, 0);
    const t3Sha2 = (await spawnAsync(realGit, ["rev-parse", "HEAD"], { cwd: t3Dir, env: gitEnv, encoding: "utf8" })).stdout.trim();
    assert.equal(
      (await spawnAsync(realGit, ["update-index", "--cacheinfo", `160000,${t3Sha2},t3code`], { cwd: outerRepo, env: gitEnv })).status,
      0,
    );
    assert.equal((await spawnAsync(realGit, ["commit", "-q", "-m", "outer-2"], { cwd: outerRepo, env: gitEnv })).status, 0);

    const failModeFile = join(work, "git-fail-subcmd");
    const headFailExitFile = join(work, "git-head-fail-rc");
    writeFileSync(headFailExitFile, "128\n");
    writeFileSync(
      join(mockGitBin, "git"),
      `#!/usr/bin/env bash
FAIL_CMD="$(tr -d '\\n' < "${failModeFile}" 2>/dev/null || true)"
if [ "$FAIL_CMD" = "head-verify" ]; then
  has_rev_parse=0
  has_head_commit=0
  for arg in "$@"; do
    if [ "$arg" = "rev-parse" ]; then has_rev_parse=1; fi
    if [ "$arg" = "HEAD^{commit}" ]; then has_head_commit=1; fi
  done
  if [ "$has_rev_parse" -eq 1 ] && [ "$has_head_commit" -eq 1 ]; then
    echo "simulated selective HEAD^{commit} verification failure" >&2
    exit "$(tr -d '\\n' < "${headFailExitFile}")"
  fi
fi
for arg in "$@"; do
  if [ -n "$FAIL_CMD" ] && [ "$arg" = "$FAIL_CMD" ]; then
    echo "simulated git $FAIL_CMD failure" >&2
    exit 128
  fi
done
exec "${realGit}" "$@"
`,
      { mode: 0o755 },
    );

    const mockEnv = { ...cleanBaseEnv, PATH: `${mockGitBin}:${cleanBaseEnv.PATH || ""}` };

    // Selective HEAD^{commit} verification failure on a populated symbolic branch (with unstaged edit)
    // must return BLOCKED (exit 2) for BOTH exit 128 and exit 1 — never masquerading as an unborn repo (exit 3)!
    writeFileSync(join(t3Dir, "src/unborn.ts"), "export const u = 3;\n");
    writeFileSync(failModeFile, "head-verify\n");
    for (const injectedRc of ["128", "1"]) {
      writeFileSync(headFailExitFile, `${injectedRc}\n`);
      const scriptHeadFail = await spawnAsync("bash", ["scripts/t3code-fast-check.sh", "--t3-dir", t3Dir], {
        cwd: outerRepo,
        env: mockEnv,
        encoding: "utf8",
      });
      assert.equal(
        scriptHeadFail.status,
        EXIT_BLOCKED,
        `populated symbolic branch with selective HEAD^{commit} exit ${injectedRc} must return BLOCKED (2), got ${scriptHeadFail.status}`,
      );

      const outerScriptHeadFail = await spawnAsync("bash", ["scripts/t3code-fast-check.sh"], {
        cwd: outerRepo,
        env: mockEnv,
        encoding: "utf8",
      });
      assert.equal(outerScriptHeadFail.status, EXIT_BLOCKED);

      const preflightHeadFail = await runPreflightAsync(outerRepo, { env: mockEnv });
      assert.equal(preflightHeadFail.status, "BLOCKED");
      assert.equal(preflightHeadFail.exitCode, EXIT_BLOCKED);
    }

    for (const subcmd of ["diff", "ls-files", "ls-tree"]) {
      writeFileSync(failModeFile, `${subcmd}\n`);
      const res = await runPreflightAsync(outerRepo, { baseRef: outerSha1, env: mockEnv });
      assert.equal(res.status, "BLOCKED", `expected runPreflightAsync BLOCKED when git ${subcmd} fails`);
      assert.equal(res.exitCode, EXIT_BLOCKED, `expected exitCode 2 when git ${subcmd} fails`);
      assert.match(res.reason || res.checks.map((c) => c.reason).join(" "), new RegExp(`git.*${subcmd}`, "i"));
    }

    // Even dryRun must report BLOCKED when git ls-tree fails resolving the outer t3code gitlink.
    writeFileSync(failModeFile, "ls-tree\n");
    const dryLsTreeFail = await runPreflightAsync(outerRepo, { baseRef: outerSha1, dryRun: true, env: mockEnv });
    assert.equal(dryLsTreeFail.status, "BLOCKED");
    assert.equal(dryLsTreeFail.exitCode, EXIT_BLOCKED);

    // Direct t3code-fast-check.sh invocation must exit 2 (BLOCKED) when outer git ls-tree fails.
    const directLsTreeFail = await spawnAsync("bash", ["scripts/t3code-fast-check.sh"], {
      cwd: outerRepo,
      env: mockEnv,
      encoding: "utf8",
    });
    assert.equal(directLsTreeFail.status, EXIT_BLOCKED);
    assert.match(directLsTreeFail.stderr, /failed to resolve outer HEAD gitlink/);

    // Corrupted inner .git/HEAD (neither valid commit nor symbolic ref) must also exit 2 (BLOCKED).
    writeFileSync(failModeFile, "");
    writeFileSync(join(t3Dir, ".git/HEAD"), "corrupt-head-not-a-ref\n");
    const corruptHeadRun = await spawnAsync("bash", ["scripts/t3code-fast-check.sh"], {
      cwd: outerRepo,
      env: cleanBaseEnv,
      encoding: "utf8",
    });
    assert.equal(corruptHeadRun.status, EXIT_BLOCKED);

    // Uninitialized/deinitialized t3code submodule directory (empty dir inside outer git repo) must exit 2 (BLOCKED)
    // for both default and --base invocations rather than silently walking up to the outer repository!
    rmSync(t3Dir, { recursive: true, force: true });
    mkdirSync(t3Dir, { recursive: true });
    const uninitDefault = await spawnAsync("bash", ["scripts/t3code-fast-check.sh"], {
      cwd: outerRepo,
      env: cleanBaseEnv,
      encoding: "utf8",
    });
    assert.equal(uninitDefault.status, EXIT_BLOCKED);
    assert.match(uninitDefault.stderr, /not an initialized git repository\/submodule/);

    const uninitWithBase = await spawnAsync("bash", ["scripts/t3code-fast-check.sh", "--base", "HEAD"], {
      cwd: outerRepo,
      env: cleanBaseEnv,
      encoding: "utf8",
    });
    assert.equal(uninitWithBase.status, EXIT_BLOCKED);
    assert.match(uninitWithBase.stderr, /not an initialized git repository\/submodule/);

    const uninitExplicitFile = await spawnAsync("bash", ["scripts/t3code-fast-check.sh", "--", "foo.ts"], {
      cwd: outerRepo,
      env: cleanBaseEnv,
      encoding: "utf8",
    });
    assert.equal(uninitExplicitFile.status, EXIT_BLOCKED, "explicit-file mode must also reject uninitialized t3code submodule");
    assert.match(uninitExplicitFile.stderr, /not an initialized git repository\/submodule/);

    const uninitExplicitPlan = buildPreflightPlan(outerRepo, ["t3code/foo.ts"]).find((c) => c.id === "t3code-preflight");
    assert.ok(uninitExplicitPlan);
    const uninitExplicitRunnerRes = uninitExplicitPlan.runner(outerRepo, { env: cleanBaseEnv });
    assert.equal(uninitExplicitRunnerRes.status, "BLOCKED");
    assert.match(uninitExplicitRunnerRes.reason, /not an initialized git repository\/submodule/);

    // Exporting GIT_DIR / GIT_WORK_TREE (e.g. from an outer git hook) must not bypass the uninitialized submodule guard!
    const hookEnv = {
      ...cleanBaseEnv,
      GIT_DIR: join(outerRepo, ".git"),
      GIT_WORK_TREE: t3Dir,
    };
    const hookScriptRes = await spawnAsync("bash", ["scripts/t3code-fast-check.sh"], {
      cwd: outerRepo,
      env: hookEnv,
      encoding: "utf8",
    });
    assert.equal(hookScriptRes.status, EXIT_BLOCKED, "GIT_DIR/GIT_WORK_TREE from git hook must be unset");
    assert.equal(uninitExplicitPlan.runner(outerRepo, { env: hookEnv }).status, "BLOCKED");

    const uninitPreflightOnSubdir = await runPreflightAsync(t3Dir);
    assert.equal(uninitPreflightOnSubdir.status, "BLOCKED");
    assert.equal(uninitPreflightOnSubdir.exitCode, EXIT_BLOCKED);

    // NUL-delimited Git discovery + exact array deduplication for quoted, backslash, tab, newline, and pipe filenames.
    if (process.platform !== "win32") {
      const specialDir = join(work, "t3-special");
      mkdirSync(join(specialDir, "node_modules/.bin"), { recursive: true });
      const vpJsonLog = join(work, "vp-special.jsonl");
      writeFileSync(
        join(specialDir, "node_modules/.bin/vp"),
        `#!${process.execPath}
const fs = require("node:fs");
fs.appendFileSync(${JSON.stringify(vpJsonLog)}, JSON.stringify(process.argv.slice(2)) + "\\n");
`,
        { mode: 0o755 },
      );
      assert.equal((await spawnAsync(realGit, ["init", "-q"], { cwd: specialDir, env: gitEnv })).status, 0);
      writeFileSync(join(specialDir, "plain.ts"), "export const p = 1;\n");
      writeFileSync(join(specialDir, "a|b.ts"), "export const p1 = 1;\n");
      assert.equal((await spawnAsync(realGit, ["add", "."], { cwd: specialDir, env: gitEnv })).status, 0);
      assert.equal((await spawnAsync(realGit, ["commit", "-q", "-m", "special-init"], { cwd: specialDir, env: gitEnv })).status, 0);

      // Modify tracked plain.ts and a|b.ts (so they show up in git diff HEAD) AND stage a|b.ts (testing exact deduplication without '|' collision),
      // plus create untracked quote, backslash, tab, newline, and second pipe files.
      writeFileSync(join(specialDir, "plain.ts"), "export const p = 2;\n");
      writeFileSync(join(specialDir, "a|b.ts"), "export const p1 = 2;\n");
      assert.equal((await spawnAsync(realGit, ["add", "a|b.ts"], { cwd: specialDir, env: gitEnv })).status, 0);
      writeFileSync(join(specialDir, "a|b.ts"), "export const p1 = 3;\n");

      const specialNames = ['a"b.ts', "a\\b.ts", "a\tb.ts", "a\nb.ts", "a|b|c.ts"];
      for (const name of specialNames) {
        writeFileSync(join(specialDir, name), "export const s = 1;\n");
      }

      const specialRun = await spawnAsync("bash", ["scripts/t3code-fast-check.sh", "--t3-dir", specialDir], {
        cwd: outerRepo,
        env: cleanBaseEnv,
        encoding: "utf8",
      });
      assert.equal(specialRun.status, EXIT_PASS, `expected special-character filenames to pass: ${specialRun.stderr}`);

      const vpCalls = readFileSyncSafe(vpJsonLog)
        .trim()
        .split("\n")
        .filter(Boolean)
        .map((line) => JSON.parse(line));
      const fmtCall = vpCalls.find((argv) => argv[0] === "fmt" && argv[1] === "--check");
      const lintCall = vpCalls.find((argv) => argv[0] === "lint");
      assert.ok(fmtCall, "missing vp fmt --check call");
      assert.ok(lintCall, "missing vp lint call");

      const expectedArgs = ["./plain.ts", "./a|b.ts", './a"b.ts', "./a\\b.ts", "./a\tb.ts", "./a\nb.ts", "./a|b|c.ts"];
      assert.equal(fmtCall.slice(2).length, expectedArgs.length, `expected each file once in fmt: ${JSON.stringify(fmtCall)}`);
      assert.equal(lintCall.slice(1).length, expectedArgs.length, `expected each file once in lint: ${JSON.stringify(lintCall)}`);
      for (const exp of expectedArgs) {
        assert.equal(fmtCall.slice(2).filter((x) => x === exp).length, 1, `missing or duplicate ${JSON.stringify(exp)} in fmt`);
        assert.equal(lintCall.slice(1).filter((x) => x === exp).length, 1, `missing or duplicate ${JSON.stringify(exp)} in lint`);
      }

      writeFileSync(failModeFile, "ls-files\n");
      const specialFailRun = await spawnAsync("bash", ["scripts/t3code-fast-check.sh", "--t3-dir", specialDir], {
        cwd: outerRepo,
        env: mockEnv,
        encoding: "utf8",
      });
      assert.equal(specialFailRun.status, EXIT_BLOCKED, "failed git -z discovery must return BLOCKED (2)");
    }
  } finally {
    rmSync(work, { recursive: true, force: true });
  }
});



test("Git fixture tests and scripts-node-tests runner preserve caller GIT_INDEX_FILE, GIT_DIR, and GIT_WORK_TREE", async () => {
  if (process.env.OG_CALLER_GIT_ISOLATION_PROBE === "1") {
    return;
  }
  const work = mkdtempSync(join(tmpdir(), "og-caller-git-isolation-"));
  try {
    const callerRepo = join(work, "caller-repo");
    const callerIndex = join(work, "external-caller.index");
    const absentCallerIndex = join(work, "absent-external.index");
    const childSentinel = join(work, "executed-child-tests.log");
    mkdirSync(callerRepo, { recursive: true });
    const gitEnv = {
      ...cleanBaseEnv,
      GIT_AUTHOR_NAME: "caller",
      GIT_AUTHOR_EMAIL: "caller@example.com",
      GIT_COMMITTER_NAME: "caller",
      GIT_COMMITTER_EMAIL: "caller@example.com",
    };
    assert.equal((await spawnAsync("git", ["init", "-q"], { cwd: callerRepo, env: gitEnv })).status, 0);
    writeFileSync(join(callerRepo, "caller-tracked.txt"), "caller baseline\n");
    assert.equal(
      (await spawnAsync("git", ["add", "caller-tracked.txt"], {
        cwd: callerRepo,
        env: { ...gitEnv, GIT_INDEX_FILE: callerIndex },
      })).status,
      0,
    );
    const treeSha = (await spawnAsync("git", ["write-tree"], {
      cwd: callerRepo,
      env: { ...gitEnv, GIT_INDEX_FILE: callerIndex },
      encoding: "utf8",
    })).stdout.trim();
    const commitSha = (await spawnAsync("git", ["commit-tree", treeSha, "-m", "caller-init"], {
      cwd: callerRepo,
      env: gitEnv,
      encoding: "utf8",
    })).stdout.trim();
    assert.equal((await spawnAsync("git", ["update-ref", "HEAD", commitSha], { cwd: callerRepo, env: gitEnv })).status, 0);

    const beforeHead = (await spawnAsync("git", ["rev-parse", "HEAD"], { cwd: callerRepo, env: gitEnv, encoding: "utf8" })).stdout.trim();
    const beforeIndex = (await spawnAsync("git", ["ls-files", "--stage"], {
      cwd: callerRepo,
      env: { ...gitEnv, GIT_INDEX_FILE: callerIndex },
      encoding: "utf8",
    })).stdout;
    const beforeIndexBytes = readFileSync(callerIndex);

    // Strip NODE_TEST_CONTEXT / NODE_TEST_WORKER_ID so Node 26 does not skip nested node --test execution!
    const baseSubtestEnv = sanitizedNodeTestEnv(cleanBaseEnv);
    const pollutedCallerEnv = {
      ...baseSubtestEnv,
      OG_CALLER_GIT_ISOLATION_PROBE: "1",
      OG_ISOLATION_CHILD_SENTINEL: childSentinel,
      GIT_DIR: join(callerRepo, ".git"),
      GIT_WORK_TREE: callerRepo,
      GIT_INDEX_FILE: callerIndex,
    };

    const [directTestRun, offlinePopulatedRun, offlineAbsentIndexRun] = await awaitAllSettledOrThrow([
      spawnAsync(
        process.execPath,
        [
          "--test",
          "--test-name-pattern=^(preflight runners report BLOCKED|t3code-fast-check|runPreflightAsync and t3code|classifyChangedFiles routes t3code)",
          "scripts/harness-audit.test.mjs",
        ],
        { cwd: repoRoot, env: pollutedCallerEnv },
      ),
      spawnAsync(
        process.execPath,
        [
          "--test",
          "--test-name-pattern=^(publish-changed|t3code-preflight)",
          "scripts/offline-and-publish.test.mjs",
        ],
        { cwd: repoRoot, env: pollutedCallerEnv },
      ),
      spawnAsync(
        process.execPath,
        [
          "--test",
          "--test-name-pattern=^publish-changed warns when explicit",
          "scripts/offline-and-publish.test.mjs",
        ],
        {
          cwd: repoRoot,
          env: { ...pollutedCallerEnv, GIT_INDEX_FILE: absentCallerIndex },
        },
      ),
    ]);
    assert.equal(directTestRun.status, 0, `fixture tests failed under caller GIT_INDEX_FILE:\n${directTestRun.stdout}\n${directTestRun.stderr}`);
    assert.equal(/Skipping running files|recursive/i.test(`${directTestRun.stdout}\n${directTestRun.stderr}`), false);
    assert.match(directTestRun.stdout, /pass 7\b/);

    assert.equal(
      offlinePopulatedRun.status,
      0,
      `offline-and-publish Git fixtures failed under caller GIT_INDEX_FILE:\n${offlinePopulatedRun.stdout}\n${offlinePopulatedRun.stderr}`,
    );
    assert.equal(/Skipping running files|recursive/i.test(`${offlinePopulatedRun.stdout}\n${offlinePopulatedRun.stderr}`), false);
    assert.match(offlinePopulatedRun.stdout, /pass 5\b/);

    assert.equal(offlineAbsentIndexRun.status, 0, `${offlineAbsentIndexRun.stdout}\n${offlineAbsentIndexRun.stderr}`);
    assert.match(offlineAbsentIndexRun.stdout, /pass 1\b/);
    assert.equal(existsSync(absentCallerIndex), false, "fixture git add created external caller GIT_INDEX_FILE");

    // Positive execution proof from inside the child test callbacks themselves (defeating any silent-skip false green).
    assert.equal(existsSync(childSentinel), true, "child fixture tests did not actually execute their bodies");
    const sentinelLog = readFileSync(childSentinel, "utf8");
    assert.match(sentinelLog, /^harness-t3-fast-check$/m);
    assert.match(sentinelLog, /^harness-t3-fast-check-ext$/m);
    assert.match(sentinelLog, /^harness-t3-closeout-parity$/m);
    assert.match(sentinelLog, /^offline-publish-omit$/m);

    const afterDirectHead = (await spawnAsync("git", ["rev-parse", "HEAD"], { cwd: callerRepo, env: gitEnv, encoding: "utf8" })).stdout.trim();
    const afterDirectIndex = (await spawnAsync("git", ["ls-files", "--stage"], {
      cwd: callerRepo,
      env: { ...gitEnv, GIT_INDEX_FILE: callerIndex },
      encoding: "utf8",
    })).stdout;
    assert.equal(afterDirectHead, beforeHead, "fixture tests mutated caller HEAD");
    assert.equal(afterDirectIndex, beforeIndex, `fixture tests mutated caller GIT_INDEX_FILE:\n${afterDirectIndex}`);
    assert.equal(Buffer.compare(readFileSync(callerIndex), beforeIndexBytes), 0, "caller index bytes changed");
    assert.deepEqual(readdirSync(callerRepo).sort(), [".git", "caller-tracked.txt"]);
    assert.equal(readFileSync(join(callerRepo, "caller-tracked.txt"), "utf8"), "caller baseline\n");

    // Also verify scripts-node-tests preflight runner strips BOTH GIT_* and NODE_TEST_CONTEXT/NODE_TEST_WORKER_ID before spawning node --test.
    const tmpScriptRepo = join(work, "script-runner-repo");
    const probeExecutedFile = join(work, "probe-executed.ok");
    mkdirSync(join(tmpScriptRepo, "scripts"), { recursive: true });
    writeFileSync(join(tmpScriptRepo, "scripts/probe.mjs"), "export const ok = true;\n");
    writeFileSync(
      join(tmpScriptRepo, "scripts/probe.test.mjs"),
      [
        'import assert from "node:assert/strict";',
        'import { writeFileSync } from "node:fs";',
        'import { describe, test } from "node:test";',
        'test("GIT_* and NODE_TEST_CONTEXT stripped by scripts-node-tests", () => {',
        '  assert.equal(process.env.GIT_INDEX_FILE, undefined);',
        '  assert.equal(process.env.GIT_DIR, undefined);',
        '  assert.equal(process.env.GIT_WORK_TREE, undefined);',
        '  assert.equal(process.env.GIT_COMMON_DIR, undefined);',
        `  writeFileSync(${JSON.stringify(probeExecutedFile)}, "ran\\n");`,
        "});",
      ].join("\n"),
    );
    const scriptCheck = buildPreflightPlan(tmpScriptRepo, ["scripts/probe.mjs"]).find((c) => c.id === "scripts-node-tests");
    assert.ok(scriptCheck);
    const runnerRes = scriptCheck.runner(tmpScriptRepo, {
      env: { ...pollutedCallerEnv, NODE_TEST_CONTEXT: "child-v8", NODE_TEST_WORKER_ID: "1" },
    });
    assert.equal(runnerRes.status, "PASS", `scripts-node-tests runner failed: ${runnerRes.reason}`);
    assert.equal(existsSync(probeExecutedFile), true, "scripts-node-tests child test was skipped under NODE_TEST_CONTEXT=child-v8");
  } finally {
    rmSync(work, { recursive: true, force: true });
  }
});

test("t3code-fast-check.sh supports --fix, literal sibling <stem>.*.test.ts(x) discovery, --browser opt-in, per-file React Compiler checks, and symlink guards", async () => {
  if (cleanBaseEnv.OG_ISOLATION_CHILD_SENTINEL) {
    appendFileSync(cleanBaseEnv.OG_ISOLATION_CHILD_SENTINEL, "harness-t3-fast-check-ext\n");
  }
  const work = mkdtempSync(join(tmpdir(), "og-t3-fast-ext-"));
  try {
    const outerRepo = join(work, "outer");
    const t3Dir = join(outerRepo, "t3code");
    const outsideDir = join(work, "outside");
    const node26ShimBin = join(work, "node26/bin");
    mkdirSync(join(outerRepo, "scripts"), { recursive: true });
    mkdirSync(join(t3Dir, "apps/web/src/routes"), { recursive: true });
    mkdirSync(join(t3Dir, "apps/mobile/src/state"), { recursive: true });
    mkdirSync(join(t3Dir, "node_modules/.bin"), { recursive: true });
    mkdirSync(outsideDir, { recursive: true });
    mkdirSync(node26ShimBin, { recursive: true });

    writeFileSync(
      join(node26ShimBin, "node"),
      `#!/usr/bin/env bash
if [ "\${1:-}" = "-p" ]; then echo "26"; exit 0; fi
if [ "\${1:-}" = "-v" ]; then echo "v26.14.0"; exit 0; fi
exec ${JSON.stringify(process.execPath)} "$@"
`,
      { mode: 0o755 },
    );
    const testEnv = { ...cleanBaseEnv, T3_NODE26_BIN: node26ShimBin, OPENGENT_REMOTE: "1" };

    writeFileSync(
      join(outerRepo, "scripts/t3code-fast-check.sh"),
      readFileSyncSafe(join(repoRoot, "scripts/t3code-fast-check.sh")),
      { mode: 0o755 },
    );

    const vpLog = join(work, "vp-ext.log");
    const vpEnvLog = join(work, "vp-ext-env.log");
    const fmtCheckExitFile = join(work, "fmt-check.exit");
    writeFileSync(fmtCheckExitFile, "0\n");
    writeFileSync(
      join(t3Dir, "node_modules/.bin/vp"),
      `#!/usr/bin/env bash
line="vp"
for a in "$@"; do
  line="$line [$a]"
done
printf '%s\\n' "$line" >> "${vpLog}"
if [ "\${1:-}" = "test" ]; then
  if [ "\${OPENGENT_REMOTE+set}" = "set" ]; then
    printf 'set:%s\\n' "$OPENGENT_REMOTE" >> "${vpEnvLog}"
  else
    printf 'unset\\n' >> "${vpEnvLog}"
  fi
fi
if [ "\${1:-}" = "fmt" ] && [ "\${2:-}" = "--check" ]; then
  exit "$(tr -d '\\n' < "${fmtCheckExitFile}")"
fi
exit 0
`,
      { mode: 0o755 },
    );

    const gitEnv = {
      ...cleanBaseEnv,
      GIT_AUTHOR_NAME: "test",
      GIT_AUTHOR_EMAIL: "test@example.com",
      GIT_COMMITTER_NAME: "test",
      GIT_COMMITTER_EMAIL: "test@example.com",
    };
    assert.equal((await spawnAsync("git", ["init", "-q"], { cwd: outerRepo, env: gitEnv })).status, 0);
    assert.equal((await spawnAsync("git", ["init", "-q"], { cwd: t3Dir, env: gitEnv })).status, 0);
    writeFileSync(join(t3Dir, "apps/web/src/reactCompilerCoverage.test.ts"), "export {};\n");
    writeFileSync(join(t3Dir, "apps/mobile/src/reactCompilerCoverage.test.ts"), "export {};\n");
    writeFileSync(join(t3Dir, "apps/web/src/routes/[id].tsx"), "export const Page = () => null;\n");
    writeFileSync(join(t3Dir, "apps/web/src/routes/[id].logic.test.ts"), "export {};\n");
    writeFileSync(join(t3Dir, "apps/web/src/routes/[id].browser.test.tsx"), "export {};\n");
    // Decoy matching glob character class [id] ('i.logic.test.ts') must NOT be selected when [id].tsx changes.
    writeFileSync(join(t3Dir, "apps/web/src/routes/i.logic.test.ts"), "export {};\n");
    writeFileSync(join(t3Dir, "apps/web/src/routes/$threadId.tsx"), "export const Thread = () => null;\n");
    writeFileSync(join(t3Dir, "apps/mobile/src/state/threadOutbox.ts"), "export const outbox = 1;\n");
    writeFileSync(join(t3Dir, "apps/mobile/src/state/threadOutbox.permissions.test.ts"), "export {};\n");
    writeFileSync(join(t3Dir, "apps/mobile/src/state/.hidden.ts"), "export const h = 1;\n");
    writeFileSync(join(t3Dir, "apps/mobile/src/state/.hidden.unit.test.ts"), "export {};\n");
    assert.equal((await spawnAsync("git", ["add", "."], { cwd: t3Dir, env: gitEnv })).status, 0);
    assert.equal((await spawnAsync("git", ["commit", "-q", "-m", "init"], { cwd: t3Dir, env: gitEnv })).status, 0);

    // 1) Default --check failure prints actionable --fix / make t3-fast-fix remediation hint.
    writeFileSync(fmtCheckExitFile, "1\n");
    const fmtFailRun = await spawnAsync(
      "bash",
      ["scripts/t3code-fast-check.sh", "--t3-dir", t3Dir, "--", "apps/web/src/routes/[id].tsx"],
      { cwd: outerRepo, env: testEnv, encoding: "utf8" },
    );
    assert.equal(fmtFailRun.status, 1);
    assert.match(fmtFailRun.stderr, /t3code-fast-check\.sh --fix/);
    assert.match(fmtFailRun.stderr, /make t3-fast-fix/);

    // 2) --fix runs vp fmt --write, literal sibling [id].logic.test.ts (skipping i.logic.test.ts and browser test),
    // reports browser_skipped=1, and runs regex-escaped React Compiler coverage for Web + Mobile!
    writeFileSync(vpLog, "");
    const fixDryRun = await spawnAsync(
      "bash",
      [
        "scripts/t3code-fast-check.sh",
        "--t3-dir",
        t3Dir,
        "--fix",
        "--dry-run",
        "--",
        "apps/web/src/routes/[id].tsx",
        "apps/web/src/routes/$threadId.tsx",
        "apps/mobile/src/state/threadOutbox.ts",
        "apps/mobile/src/state/.hidden.ts",
      ],
      { cwd: outerRepo, env: testEnv, encoding: "utf8" },
    );
    assert.equal(fixDryRun.status, EXIT_PASS, fixDryRun.stderr);
    assert.match(fixDryRun.stdout, /react_compiler=4 browser_skipped=1/);
    assert.match(fixDryRun.stdout, /\[dry-run\] vp fmt --write /);
    assert.equal(readFileSyncSafe(vpLog), "");

    const fixRealRun = await spawnAsync(
      "bash",
      [
        "scripts/t3code-fast-check.sh",
        "--t3-dir",
        t3Dir,
        "--fix",
        "--",
        "apps/web/src/routes/[id].tsx",
        "apps/web/src/routes/$threadId.tsx",
        "apps/mobile/src/state/threadOutbox.ts",
        "apps/mobile/src/state/.hidden.ts",
      ],
      { cwd: outerRepo, env: testEnv, encoding: "utf8" },
    );
    assert.equal(fixRealRun.status, EXIT_PASS, fixRealRun.stderr);
    const fixLogged = readFileSyncSafe(vpLog);
    assert.match(fixLogged, /^vp \[fmt\] \[--write\] /m);
    assert.match(fixLogged, /\[\.\/apps\/web\/src\/routes\/\[id\]\.logic\.test\.ts\]/);
    assert.match(fixLogged, /\[\.\/apps\/mobile\/src\/state\/threadOutbox\.permissions\.test\.ts\]/);
    assert.match(fixLogged, /\[\.\/apps\/mobile\/src\/state\/\.hidden\.unit\.test\.ts\]/);
    assert.equal(fixLogged.includes("i.logic.test.ts"), false, "literal prefix check must not treat [id] as glob class");
    assert.equal(fixLogged.includes("[id].browser.test.tsx"), false, "browser tests stay excluded unless --browser is passed");
    assert.match(
      fixLogged,
      /^vp \[test\] \[run\] (?:\[--maxWorkers=\d+\] )?\[\.\/apps\/web\/src\/reactCompilerCoverage\.test\.ts\] \[\.\/apps\/mobile\/src\/reactCompilerCoverage\.test\.ts\] \[-t\] \[compiles apps\/web\/src\/routes\/\\\[id\\\]\\\.tsx\$\|compiles apps\/web\/src\/routes\/\\\$threadId\\\.tsx\$\|compiles src\/state\/threadOutbox\\\.ts\$\|compiles src\/state\/\\\.hidden\\\.ts\$\|\^\(\?!\.\*compiles \)\]$/m,
    );

    // 3) --browser includes sibling *.browser.test.tsx and --no-react-compiler skips compiler step.
    writeFileSync(fmtCheckExitFile, "0\n");
    writeFileSync(vpLog, "");
    const browserRun = await spawnAsync(
      "bash",
      [
        "scripts/t3code-fast-check.sh",
        "--t3-dir",
        t3Dir,
        "--browser",
        "--no-react-compiler",
        "--",
        "apps/web/src/routes/[id].tsx",
      ],
      { cwd: outerRepo, env: testEnv, encoding: "utf8" },
    );
    assert.equal(browserRun.status, EXIT_PASS, browserRun.stderr);
    assert.equal(browserRun.stdout.includes("browser_skipped="), false);
    const browserLogged = readFileSyncSafe(vpLog);
    assert.match(browserLogged, /\[\.\/apps\/web\/src\/routes\/\[id\]\.browser\.test\.tsx\]/);
    assert.equal(browserLogged.includes("reactCompilerCoverage.test.ts"), false);

    // 4) When reactCompilerCoverage.test.ts itself is changed/selected, it runs once unfiltered without duplicate -t step.
    writeFileSync(vpLog, "");
    writeFileSync(vpEnvLog, "");
    const directCompilerTestRun = await spawnAsync(
      "bash",
      [
        "scripts/t3code-fast-check.sh",
        "--t3-dir",
        t3Dir,
        "--",
        "apps/web/src/routes/$threadId.tsx",
        "apps/web/src/reactCompilerCoverage.test.ts",
      ],
      { cwd: outerRepo, env: testEnv, encoding: "utf8" },
    );
    assert.equal(directCompilerTestRun.status, EXIT_PASS, directCompilerTestRun.stderr);
    const directCompilerLogged = readFileSyncSafe(vpLog);
    const unfilteredCompilerRuns =
      directCompilerLogged.match(/^vp \[test\] \[run\].*\[\.\/apps\/web\/src\/reactCompilerCoverage\.test\.ts\].*$/gm) ?? [];
    assert.equal(unfilteredCompilerRuns.length, 1, `expected exactly 1 unfiltered compiler test run:\n${directCompilerLogged}`);
    assert.equal(directCompilerLogged.includes("[-t]"), false, "must not duplicate reactCompilerCoverage when already in TEST_FILES");
    assert.deepEqual(
      readFileSyncSafe(vpEnvLog).trim().split("\n"),
      ["unset"],
      "OPENGENT_REMOTE must be unset during vp test execution",
    );

    // 5) Mobile deletion-only & rename-away coverage (including macOS /bin/bash 3.2 empty COMPILER_TARGETS under set -u):
    //    apps/mobile/src/reactCompilerCoverage.test.ts checks KNOWN_BAILOUTS stale entries via non-per-file invariants.
    mkdirSync(join(t3Dir, "packages/shared/src"), { recursive: true });
    writeFileSync(join(t3Dir, "apps/mobile/src/state/bailoutOnly.tsx"), "export const Bail = () => null;\n");
    writeFileSync(join(t3Dir, "apps/mobile/src/state/renameMe.tsx"), "export const Ren = () => null;\n");
    assert.equal((await spawnAsync("git", ["add", "."], { cwd: t3Dir, env: gitEnv })).status, 0);
    assert.equal((await spawnAsync("git", ["commit", "-q", "-m", "add-mobile-deletion-targets"], { cwd: t3Dir, env: gitEnv })).status, 0);
    const preDeleteSha = (await spawnAsync("git", ["rev-parse", "HEAD"], { cwd: t3Dir, env: gitEnv, encoding: "utf8" })).stdout.trim();

    // 5a) Deletion-only mobile file with zero surviving sibling tests -> runs mobile non-per-file invariants under /bin/bash!
    assert.equal((await spawnAsync("git", ["rm", "-q", "apps/mobile/src/state/bailoutOnly.tsx"], { cwd: t3Dir, env: gitEnv })).status, 0);
    writeFileSync(vpLog, "");
    writeFileSync(vpEnvLog, "");
    const bash32Bin = existsSync("/bin/bash") ? "/bin/bash" : "bash";
    const mobileDeleteOnlyRun = await spawnAsync(bash32Bin, ["scripts/t3code-fast-check.sh", "--t3-dir", t3Dir], {
      cwd: outerRepo,
      env: testEnv,
      encoding: "utf8",
    });
    assert.equal(mobileDeleteOnlyRun.status, EXIT_PASS, `mobile deletion-only run failed:\n${mobileDeleteOnlyRun.stderr}`);
    assert.match(mobileDeleteOnlyRun.stdout, /fmt=0 lint=0 tests=0 react_compiler=0 mobile_compiler_removed=1/);
    const mobileDeleteLogged = readFileSyncSafe(vpLog);
    assert.match(
      mobileDeleteLogged,
      /^vp \[test\] \[run\] (?:\[--maxWorkers=\d+\] )?\[\.\/apps\/mobile\/src\/reactCompilerCoverage\.test\.ts\] \[-t\] \[\^\(\?!\.\*compiles \)\]$/m,
    );
    assert.deepEqual(readFileSyncSafe(vpEnvLog).trim().split("\n"), ["unset"]);

    // 5b) Committed rename of mobile file outside apps/mobile/src/ + deletion of mobile file WITH surviving sibling test:
    assert.equal(
      (await spawnAsync("git", ["mv", "apps/mobile/src/state/renameMe.tsx", "packages/shared/src/movedOut.tsx"], {
        cwd: t3Dir,
        env: gitEnv,
      })).status,
      0,
    );
    assert.equal((await spawnAsync("git", ["rm", "-q", "apps/mobile/src/state/threadOutbox.ts"], { cwd: t3Dir, env: gitEnv })).status, 0);
    assert.equal((await spawnAsync("git", ["commit", "-q", "-m", "delete-and-move-mobile"], { cwd: t3Dir, env: gitEnv })).status, 0);
    writeFileSync(vpLog, "");
    const mixedMoveDeleteRun = await spawnAsync(
      bash32Bin,
      ["scripts/t3code-fast-check.sh", "--t3-dir", t3Dir, "--base", preDeleteSha],
      { cwd: outerRepo, env: testEnv, encoding: "utf8" },
    );
    assert.equal(mixedMoveDeleteRun.status, EXIT_PASS, mixedMoveDeleteRun.stderr);
    assert.match(mixedMoveDeleteRun.stdout, /mobile_compiler_removed=3/);
    const mixedMoveLogged = readFileSyncSafe(vpLog);
    assert.match(mixedMoveLogged, /\[\.\/packages\/shared\/src\/movedOut\.tsx\]/);
    assert.match(
      mixedMoveLogged,
      /\[\.\/apps\/mobile\/src\/state\/threadOutbox\.permissions\.test\.ts\]/,
      "surviving sibling test of deleted mobile source must still run",
    );
    assert.match(
      mixedMoveLogged,
      /^vp \[test\] \[run\] (?:\[--maxWorkers=\d+\] )?\[\.\/apps\/mobile\/src\/reactCompilerCoverage\.test\.ts\] \[-t\] \[\^\(\?!\.\*compiles \)\]$/m,
    );

    // 6) Symlink escape on sibling .browser.test.tsx (even without --browser!) or on reactCompilerCoverage.test.ts -> BLOCKED (2) with zero vp calls.
    if (process.platform !== "win32") {
      writeFileSync(join(outsideDir, "evil.test.ts"), "export {};\n");
      rmSync(join(t3Dir, "apps/web/src/routes/[id].browser.test.tsx"), { force: true });
      symlinkSync(join(outsideDir, "evil.test.ts"), join(t3Dir, "apps/web/src/routes/[id].browser.test.tsx"));
      writeFileSync(vpLog, "");
      const escBrowserSym = await spawnAsync(
        "bash",
        ["scripts/t3code-fast-check.sh", "--t3-dir", t3Dir, "--", "apps/web/src/routes/[id].tsx"],
        { cwd: outerRepo, env: testEnv, encoding: "utf8" },
      );
      assert.equal(escBrowserSym.status, EXIT_BLOCKED);
      assert.equal(readFileSyncSafe(vpLog), "", "vp must not execute when sibling browser test escapes T3_DIR");
      rmSync(join(t3Dir, "apps/web/src/routes/[id].browser.test.tsx"), { force: true });

      rmSync(join(t3Dir, "apps/web/src/reactCompilerCoverage.test.ts"), { force: true });
      symlinkSync(join(outsideDir, "evil.test.ts"), join(t3Dir, "apps/web/src/reactCompilerCoverage.test.ts"));
      writeFileSync(vpLog, "");
      const escCompilerSym = await spawnAsync(
        "bash",
        ["scripts/t3code-fast-check.sh", "--t3-dir", t3Dir, "--", "apps/web/src/routes/$threadId.tsx"],
        { cwd: outerRepo, env: testEnv, encoding: "utf8" },
      );
      assert.equal(escCompilerSym.status, EXIT_BLOCKED);
      assert.equal(readFileSyncSafe(vpLog), "", "vp must not execute when reactCompilerCoverage.test.ts escapes T3_DIR");
    }
  } finally {
    rmSync(work, { recursive: true, force: true });
  }
});

async function setupT3CloseoutFixture(work) {
  const nonGitDir = join(work, "non-git");
  const t3BareOrigin = join(work, "t3-origin.git");
  const outerRepo = join(work, "outer");
  const t3Dir = join(outerRepo, "t3code");
  mkdirSync(nonGitDir, { recursive: true });
  mkdirSync(t3BareOrigin, { recursive: true });
  mkdirSync(join(outerRepo, "admin-web/src/routes"), { recursive: true });
  mkdirSync(join(outerRepo, "scripts"), { recursive: true });
  mkdirSync(join(t3Dir, "apps/web/src"), { recursive: true });

  writeFileSync(
    join(outerRepo, "scripts/t3code-fast-check.sh"),
    readFileSyncSafe(join(repoRoot, "scripts/t3code-fast-check.sh")),
    { mode: 0o755 },
  );

  const auditCliPath = join(repoRoot, "scripts/harness-audit.mjs");
  const modeHeadingPrefix = {
    preflight: "# OpenGent Harness Preflight",
    changed: "# OpenGent Changed-Surface Routing",
  };
  const runModes = async ({ root = outerRepo, cwd = outerRepo, extraArgs = [], dryRun = true, withMd = false }, assertFn) => {
    await awaitAllSettledOrThrow(
      ["preflight", "changed"].map(async (mode) => {
        const modeArgs = [auditCliPath, "--root", root, "--mode", mode, ...extraArgs];
        if (mode === "preflight" && dryRun) modeArgs.push("--dry-run");
        if (withMd) {
          const [jsonRun, mdRun] = await awaitAllSettledOrThrow([
            spawnAsync(process.execPath, [...modeArgs, "--json"], { cwd, env: cleanBaseEnv, encoding: "utf8" }),
            spawnAsync(process.execPath, modeArgs, { cwd, env: cleanBaseEnv, encoding: "utf8" }),
          ]);
          assertFn(mode, jsonRun, mdRun);
        } else {
          const jsonRun = await spawnAsync(process.execPath, [...modeArgs, "--json"], {
            cwd,
            env: cleanBaseEnv,
            encoding: "utf8",
          });
          assertFn(mode, jsonRun);
        }
      }),
    );
  };

  const gitEnv = {
    ...cleanBaseEnv,
    GIT_AUTHOR_NAME: "test",
    GIT_AUTHOR_EMAIL: "test@example.com",
    GIT_COMMITTER_NAME: "test",
    GIT_COMMITTER_EMAIL: "test@example.com",
  };
  assert.equal((await spawnAsync("git", ["init", "--bare", "-q", "-b", "main"], { cwd: t3BareOrigin, env: gitEnv })).status, 0);
  assert.equal((await spawnAsync("git", ["init", "-q", "-b", "main"], { cwd: t3Dir, env: gitEnv })).status, 0);
  assert.equal((await spawnAsync("git", ["remote", "add", "origin", t3BareOrigin], { cwd: t3Dir, env: gitEnv })).status, 0);
  writeFileSync(join(t3Dir, "apps/web/src/feature.ts"), "export const v = 1;\n");
  assert.equal((await spawnAsync("git", ["add", "."], { cwd: t3Dir, env: gitEnv })).status, 0);
  assert.equal((await spawnAsync("git", ["commit", "-q", "-m", "t3-base"], { cwd: t3Dir, env: gitEnv })).status, 0);
  const t3BaseSha = (await spawnAsync("git", ["rev-parse", "HEAD"], { cwd: t3Dir, env: gitEnv, encoding: "utf8" })).stdout.trim();
  assert.equal((await spawnAsync("git", ["push", "-q", "-u", "origin", "main"], { cwd: t3Dir, env: gitEnv })).status, 0);

  assert.equal((await spawnAsync("git", ["init", "-q", "-b", "main"], { cwd: outerRepo, env: gitEnv })).status, 0);
  writeFileSync(join(outerRepo, "admin-web/src/routes/index.tsx"), "export const Home = () => null;\n");
  assert.equal(
    (await spawnAsync("git", ["add", "admin-web/src/routes/index.tsx", "scripts/t3code-fast-check.sh"], {
      cwd: outerRepo,
      env: gitEnv,
    })).status,
    0,
  );
  assert.equal(
    (await spawnAsync("git", ["update-index", "--add", "--cacheinfo", `160000,${t3BaseSha},t3code`], { cwd: outerRepo, env: gitEnv })).status,
    0,
  );
  assert.equal((await spawnAsync("git", ["commit", "-q", "-m", "outer-base"], { cwd: outerRepo, env: gitEnv })).status, 0);
  const outerBaseSha = (await spawnAsync("git", ["rev-parse", "HEAD"], { cwd: outerRepo, env: gitEnv, encoding: "utf8" })).stdout.trim();

  return { nonGitDir, t3BareOrigin, outerRepo, t3Dir, t3BaseSha, outerBaseSha, gitEnv, modeHeadingPrefix, runModes };
}

async function advanceT3MergedLeg1(fx) {
  const { outerRepo, t3Dir, gitEnv } = fx;
  mkdirSync(join(t3Dir, "apps/web/src/opengent"), { recursive: true });
  mkdirSync(join(t3Dir, "packages/client-runtime/src"), { recursive: true });
  mkdirSync(join(t3Dir, "apps/server/src"), { recursive: true });
  mkdirSync(join(t3Dir, "apps/mobile-nitro/src/state"), { recursive: true });
  writeFileSync(join(t3Dir, "apps/web/src/feature.ts"), "export const v = 2;\n");
  writeFileSync(join(t3Dir, "apps/web/src/opengent/trustDomain.ts"), "export const td = 'v2';\n");
  writeFileSync(join(t3Dir, "packages/client-runtime/src/mcpServerForm.ts"), "export const form = 1;\n");
  assert.equal((await spawnAsync("git", ["add", "."], { cwd: t3Dir, env: gitEnv })).status, 0);
  assert.equal((await spawnAsync("git", ["commit", "-q", "-m", "t3-merged-leg1"], { cwd: t3Dir, env: gitEnv })).status, 0);
  const t3MergedSha = (await spawnAsync("git", ["rev-parse", "HEAD"], { cwd: t3Dir, env: gitEnv, encoding: "utf8" })).stdout.trim();
  assert.equal((await spawnAsync("git", ["push", "-q", "origin", "main"], { cwd: t3Dir, env: gitEnv })).status, 0);

  writeFileSync(join(outerRepo, "admin-web/src/routes/index.tsx"), "export const Home = () => 'v2';\n");
  assert.equal((await spawnAsync("git", ["add", "admin-web/src/routes/index.tsx"], { cwd: outerRepo, env: gitEnv })).status, 0);
  assert.equal(
    (await spawnAsync("git", ["update-index", "--cacheinfo", `160000,${t3MergedSha},t3code`], { cwd: outerRepo, env: gitEnv })).status,
    0,
  );
  assert.equal((await spawnAsync("git", ["commit", "-q", "-m", "outer-bump-gitlink"], { cwd: outerRepo, env: gitEnv })).status, 0);
  const outerAdvancedMainSha = (await spawnAsync("git", ["rev-parse", "HEAD"], {
    cwd: outerRepo,
    env: gitEnv,
    encoding: "utf8",
  })).stdout.trim();
  return { t3MergedSha, outerAdvancedMainSha };
}

test("classifyChangedFiles routes t3code submodule and harness-audit emits baseline-pinned post-review t3code suite, phase-ordered Markdown, and normalized JSON across preflight and changed modes", async () => {
  if (cleanBaseEnv.OG_ISOLATION_CHILD_SENTINEL) {
    appendFileSync(cleanBaseEnv.OG_ISOLATION_CHILD_SENTINEL, "harness-t3-closeout-parity\n");
  }
  const routed = classifyChangedFiles(["t3code", "t3code/apps/web/src/opengent/trustDomain.ts"]);
  assert.deepEqual(routed.unmatched, []);
  assert.deepEqual(
    routed.matched.map((m) => m.id),
    ["t3code-submodule"],
  );

  // Without repoRoot, baseline is explicitly unavailable and never emits argless 'vp run check:changed --compact'.
  const noRootSuites = computePreCloseoutSuites(["t3code/apps/web/src/opengent/trustDomain.ts"]);
  const noRootT3 = noRootSuites.find((s) => s.id === "post-review-t3code-changed");
  assert.ok(noRootT3);
  assert.equal(noRootT3.phase, "post-review");
  assert.equal(noRootT3.baselineStatus, "unavailable");
  assert.equal(noRootT3.baselineRef, null);
  assert.match(noRootT3.command, /vp run check:changed <base-t3code-sha> --compact$/);

  const seq = computeReviewSequencingHint([
    "t3code/apps/web/src/opengent/trustDomain.ts",
    "server/internal/gateway/preview.go",
    "scripts/t3code-fast-check.sh",
  ]);
  assert.ok(seq && seq.triggered);
  assert.deepEqual(seq.triggers, ["t3code", "security-isolation", "workflow-harness"]);
  assert.match(seq.gateOrder, /blind-review-convergence.*heavy-closeout-once/);
  assert.equal(computeReviewSequencingHint(["docs/README.md"]), null);

  // Isolated Git fixture where t3code HEAD ALREADY equals t3code's origin/main (merged Leg 1),
  // while parent repo bumped its t3code gitlink from t3BaseSha -> t3MergedSha alongside an Admin Web route change.
  const work = mkdtempSync(join(tmpdir(), "og-t3-closeout-parity-"));
  try {
    const fx = await setupT3CloseoutFixture(work);
    const { nonGitDir, outerRepo, t3Dir, t3BaseSha, outerBaseSha, gitEnv, modeHeadingPrefix, runModes } = fx;

    // 0) Blocked-tree JSON + Markdown parity across preflight and changed: normalized fields & clean Markdown diagnostics.
    await runModes({ root: nonGitDir, cwd: nonGitDir, dryRun: false, withMd: true }, (mode, blockedRun, blockedMdRun) => {
      assert.equal(blockedRun.status, EXIT_BLOCKED, `${mode} non-git JSON must return BLOCKED`);
      const blockedReport = JSON.parse(blockedRun.stdout);
      assert.equal(blockedReport.status, "BLOCKED");
      assert.equal(Object.hasOwn(blockedReport, "base"), true, `${mode} blocked report missing base`);
      assert.equal(Object.hasOwn(blockedReport, "publishImpact"), true, `${mode} blocked report missing publishImpact`);
      assert.equal(Object.hasOwn(blockedReport, "preCloseoutSuites"), true, `${mode} blocked report missing preCloseoutSuites`);
      assert.equal(Object.hasOwn(blockedReport, "reviewSequencing"), true, `${mode} blocked report missing reviewSequencing`);
      assert.deepEqual(blockedReport.preCloseoutSuites, []);
      assert.equal(blockedReport.reviewSequencing, null);

      assert.equal(blockedMdRun.status, EXIT_BLOCKED, `${mode} non-git Markdown must return BLOCKED`);
      assert.match(blockedMdRun.stdout, new RegExp(`^${modeHeadingPrefix[mode]} \\(BLOCKED\\)`, "m"));
      assert.match(blockedMdRun.stdout, /^> .*git working tree discovery failed/m);
      assert.equal(blockedMdRun.stdout.includes("Pre-review E2E / Integration suites"), false);
      assert.equal(blockedMdRun.stdout.includes("Review & closeout sequencing"), false);
      assert.equal(blockedMdRun.stdout.includes("Post-review closeout suites"), false);
    });

    // 1) Clean-tree JSON + Markdown parity across preflight and changed: normalized fields & zero suite/review sections.
    await runModes({ dryRun: false, withMd: true }, (mode, cleanJsonRun, cleanMdRun) => {
      assert.equal(cleanJsonRun.status, 0, `${mode} clean JSON failed: ${cleanJsonRun.stderr}`);
      const cleanReport = JSON.parse(cleanJsonRun.stdout);
      assert.equal(Object.hasOwn(cleanReport, "base"), true, `${mode} clean report missing base`);
      assert.equal(Object.hasOwn(cleanReport, "publishImpact"), true, `${mode} clean report missing publishImpact`);
      assert.equal(Object.hasOwn(cleanReport, "preCloseoutSuites"), true, `${mode} clean report missing preCloseoutSuites`);
      assert.equal(Object.hasOwn(cleanReport, "reviewSequencing"), true, `${mode} clean report missing reviewSequencing`);
      assert.deepEqual(cleanReport.preCloseoutSuites, []);
      assert.equal(cleanReport.reviewSequencing, null);

      assert.equal(cleanMdRun.status, 0, `${mode} clean Markdown failed: ${cleanMdRun.stderr}`);
      assert.match(cleanMdRun.stdout, new RegExp(`^${modeHeadingPrefix[mode]} \\(PASS\\)`, "m"));
      assert.match(cleanMdRun.stdout, /^Changed files \(0\): <none>$/m);
      assert.equal(cleanMdRun.stdout.includes("Pre-review E2E / Integration suites"), false);
      assert.equal(cleanMdRun.stdout.includes("Review & closeout sequencing"), false);
      assert.equal(cleanMdRun.stdout.includes("Post-review closeout suites"), false);
    });

    mkdirSync(join(t3Dir, "apps/server/src/workspace"), { recursive: true });
    const untrackedOnlyT3File = join(t3Dir, "apps/server/src/workspace/untrackedLexer.ts");
    writeFileSync(untrackedOnlyT3File, "export const lex = 1;\n");
    await runModes({}, (mode, untrackedJsonRun) => {
      assert.equal(untrackedJsonRun.status, 0, `${mode} untracked-only t3code JSON failed: ${untrackedJsonRun.stderr}`);
      const untrackedReport = JSON.parse(untrackedJsonRun.stdout);
      assert.deepEqual(untrackedReport.changedFiles, ["t3code"]);
      assert.ok(untrackedReport.reviewSequencing && untrackedReport.reviewSequencing.triggered);
      assert.deepEqual(
        untrackedReport.reviewSequencing.boundaryMatrices.map((m) => m.id),
        ["parser-config-grammar"],
      );
      assert.deepEqual(untrackedReport.reviewSequencing.boundaryMatrices[0].matchedFiles, [
        "t3code/apps/server/src/workspace/untrackedLexer.ts",
      ]);
    });
    rmSync(untrackedOnlyT3File);

    // 2) Advance t3code (2 files) AND push to t3code origin/main so git -C t3code merge-base HEAD origin/main === HEAD!
    mkdirSync(join(t3Dir, "apps/web/src/opengent"), { recursive: true });
    mkdirSync(join(t3Dir, "packages/client-runtime/src"), { recursive: true });
    mkdirSync(join(t3Dir, "apps/server/src"), { recursive: true });
    mkdirSync(join(t3Dir, "apps/mobile-nitro/src/state"), { recursive: true });
    writeFileSync(join(t3Dir, "apps/web/src/feature.ts"), "export const v = 2;\n");
    writeFileSync(join(t3Dir, "apps/web/src/opengent/trustDomain.ts"), "export const td = 'v2';\n");
    writeFileSync(join(t3Dir, "packages/client-runtime/src/mcpServerForm.ts"), "export const form = 1;\n");
    assert.equal((await spawnAsync("git", ["add", "."], { cwd: t3Dir, env: gitEnv })).status, 0);
    assert.equal((await spawnAsync("git", ["commit", "-q", "-m", "t3-merged-leg1"], { cwd: t3Dir, env: gitEnv })).status, 0);
    const t3MergedSha = (await spawnAsync("git", ["rev-parse", "HEAD"], { cwd: t3Dir, env: gitEnv, encoding: "utf8" })).stdout.trim();
    assert.equal((await spawnAsync("git", ["push", "-q", "origin", "main"], { cwd: t3Dir, env: gitEnv })).status, 0);
    const t3MergeBaseWithOrigin = (await spawnAsync("git", ["merge-base", "HEAD", "origin/main"], {
      cwd: t3Dir,
      env: gitEnv,
      encoding: "utf8",
    })).stdout.trim();
    assert.equal(t3MergeBaseWithOrigin, t3MergedSha, "fixture precondition: t3code HEAD must equal t3code origin/main");

    // Verify over-cap fallback in t3code-fast-check.sh (both outer-gitlink auto-resolution and explicit --base)
    // preserves the verified baseline t3BaseSha and labels it as post-review closeout!
    const autoBaseOverCap = await spawnAsync("bash", ["scripts/t3code-fast-check.sh", "--max-files", "1", "--dry-run"], {
      cwd: outerRepo,
      env: cleanBaseEnv,
      encoding: "utf8",
    });
    assert.equal(autoBaseOverCap.status, 3, `expected NOT_RUN (3) over cap: ${autoBaseOverCap.stderr}`);
    assert.match(
      autoBaseOverCap.stdout,
      new RegExp(`deferring to post-review closeout 'cd t3code && \\./node_modules/\\.bin/vp run check:changed ${t3BaseSha} --compact'`),
    );

    // Advance parent repo gitlink + edit Admin Web route so both pre-review and post-review suites emit together.
    writeFileSync(join(outerRepo, "admin-web/src/routes/index.tsx"), "export const Home = () => 'v2';\n");
    assert.equal((await spawnAsync("git", ["add", "admin-web/src/routes/index.tsx"], { cwd: outerRepo, env: gitEnv })).status, 0);
    assert.equal(
      (await spawnAsync("git", ["update-index", "--cacheinfo", `160000,${t3MergedSha},t3code`], { cwd: outerRepo, env: gitEnv })).status,
      0,
    );
    assert.equal((await spawnAsync("git", ["commit", "-q", "-m", "outer-bump-gitlink"], { cwd: outerRepo, env: gitEnv })).status, 0);

    const explicitBaseOverCap = await spawnAsync(
      "bash",
      ["scripts/t3code-fast-check.sh", "--base", t3BaseSha, "--max-files", "1", "--dry-run"],
      { cwd: outerRepo, env: cleanBaseEnv, encoding: "utf8" },
    );
    assert.equal(explicitBaseOverCap.status, 3, `expected NOT_RUN (3) over cap with --base: ${explicitBaseOverCap.stderr}`);
    assert.match(
      explicitBaseOverCap.stdout,
      new RegExp(`deferring to post-review closeout 'cd t3code && \\./node_modules/\\.bin/vp run check:changed ${t3BaseSha} --compact'`),
    );

    writeFileSync(join(t3Dir, "apps/server/src/mcpServerSecrets.ts"), "export const sec = 1;\n");
    assert.equal((await spawnAsync("git", ["add", "apps/server/src/mcpServerSecrets.ts"], { cwd: t3Dir, env: gitEnv })).status, 0);
    writeFileSync(join(t3Dir, "packages/client-runtime/src/mcpServerForm.ts"), "export const form = 2;\n");
    writeFileSync(join(t3Dir, "apps/mobile-nitro/src/state/threadOutbox.logic.ts"), "export const outbox = 1;\n");

    const innerDiscovery = collectT3SubmoduleChangedFiles(outerRepo, { baseRef: outerBaseSha, env: cleanBaseEnv });
    assert.equal(innerDiscovery.status, "resolved");
    assert.equal(innerDiscovery.baselineRef, t3BaseSha);
    assert.deepEqual(innerDiscovery.files, [
      "t3code/apps/mobile-nitro/src/state/threadOutbox.logic.ts",
      "t3code/apps/server/src/mcpServerSecrets.ts",
      "t3code/apps/web/src/feature.ts",
      "t3code/apps/web/src/opengent/trustDomain.ts",
      "t3code/packages/client-runtime/src/mcpServerForm.ts",
    ]);

    await runModes({ extraArgs: ["--base", outerBaseSha], withMd: true }, (mode, jsonRun, mdRun) => {
      assert.equal(jsonRun.status, 0, `${mode} diff JSON failed: ${jsonRun.stderr}`);
      const report = JSON.parse(jsonRun.stdout);
      assert.deepEqual(report.changedFiles, ["admin-web/src/routes/index.tsx", "t3code"]);
      assert.ok(report.reviewSequencing && report.reviewSequencing.triggered, `${mode} must populate reviewSequencing`);
      assert.ok(report.reviewSequencing.triggers.includes("t3code"));
      assert.deepEqual(report.reviewSequencing.t3BoundaryDiscovery, {
        status: "resolved",
        baselineRef: t3BaseSha,
      });
      assert.deepEqual(
        report.reviewSequencing.boundaryMatrices.map((m) => ({ id: m.id, matchedFiles: m.matchedFiles })),
        [
          {
            id: "secret-scrubbing-and-destination-binding",
            matchedFiles: [
              "t3code/apps/server/src/mcpServerSecrets.ts",
              "t3code/packages/client-runtime/src/mcpServerForm.ts",
            ],
          },
          {
            id: "trust-domain-draft-and-session-epoch",
            matchedFiles: [
              "t3code/apps/mobile-nitro/src/state/threadOutbox.logic.ts",
              "t3code/apps/web/src/opengent/trustDomain.ts",
            ],
          },
        ],
      );
      const e2eSuite = report.preCloseoutSuites.find((s) => s.id === "pre-closeout-playwright-e2e");
      const t3Suite = report.preCloseoutSuites.find((s) => s.id === "post-review-t3code-changed");
      assert.ok(e2eSuite, `${mode} missing pre-closeout-playwright-e2e`);
      assert.ok(t3Suite, `${mode} missing post-review-t3code-changed`);
      assert.equal(e2eSuite.phase, "pre-review");
      assert.equal(t3Suite.phase, "post-review");
      assert.equal(t3Suite.baselineStatus, "resolved");
      assert.equal(t3Suite.baselineRef, t3BaseSha);
      assert.equal(t3Suite.command, `cd t3code && ./node_modules/.bin/vp run check:changed ${t3BaseSha} --compact`);
      if (mode === "preflight") {
        const t3PreflightCheck = report.checks.find((c) => c.id === "t3code-preflight");
        assert.ok(t3PreflightCheck);
        assert.equal(t3PreflightCheck.command, `./scripts/t3code-fast-check.sh --base ${t3BaseSha}`);
      }

      assert.equal(mdRun.status, 0, `${mode} diff Markdown failed: ${mdRun.stderr}`);
      const idxPre = mdRun.stdout.indexOf("Pre-review E2E / Integration suites (run BEFORE blind review");
      const idxSeq = mdRun.stdout.indexOf("Review & closeout sequencing (");
      const idxPost = mdRun.stdout.indexOf("Post-review closeout suites (run ONCE after blind review returns approved):");
      assert.ok(idxPre >= 0, `${mode} Markdown missing Pre-review section:\n${mdRun.stdout}`);
      assert.ok(idxSeq > idxPre, `${mode} Markdown must render Review sequencing after Pre-review suites:\n${mdRun.stdout}`);
      assert.ok(idxPost > idxSeq, `${mode} Markdown must render Post-review suites after Review sequencing:\n${mdRun.stdout}`);
      assert.match(mdRun.stdout, /`secret-scrubbing-and-destination-binding`.*mcpServerSecrets\.ts.*mcpServerForm\.ts/);
      assert.match(mdRun.stdout, /`trust-domain-draft-and-session-epoch`.*threadOutbox\.logic\.ts.*trustDomain\.ts/);
      assert.equal(
        mdRun.stdout.includes(`vp run check:changed ${t3BaseSha} --compact`),
        true,
        `${mode} Markdown must include resolved outer baseline gitlink SHA`,
      );
      assert.equal(
        mdRun.stdout.includes("BEFORE final `make lint && make test` or review"),
        false,
        `${mode} Markdown must not contain contradictory pre/post review header`,
      );
    });

    assert.equal((await spawnAsync("git", ["reset", "-q", "HEAD"], { cwd: t3Dir, env: gitEnv })).status, 0);
    assert.equal((await spawnAsync("git", ["checkout", "-q", "--", "."], { cwd: t3Dir, env: gitEnv })).status, 0);
    assert.equal((await spawnAsync("git", ["clean", "-fdq"], { cwd: t3Dir, env: gitEnv })).status, 0);
    assert.equal((await spawnAsync("git", ["checkout", "-q", "-b", "staged-target-branch", t3MergedSha], { cwd: t3Dir, env: gitEnv })).status, 0);
    mkdirSync(join(t3Dir, "packages/shared/src"), { recursive: true });
    writeFileSync(join(t3Dir, "packages/shared/src/cloneUrl.ts"), "export const cloneUrl = 1;\n");
    assert.equal((await spawnAsync("git", ["add", "."], { cwd: t3Dir, env: gitEnv })).status, 0);
    assert.equal((await spawnAsync("git", ["commit", "-q", "-m", "t3-staged-only-commit"], { cwd: t3Dir, env: gitEnv })).status, 0);
    const t3IndexOnlySha = (await spawnAsync("git", ["rev-parse", "HEAD"], { cwd: t3Dir, env: gitEnv, encoding: "utf8" })).stdout.trim();

    assert.equal((await spawnAsync("git", ["checkout", "-q", "--detach", t3BaseSha], { cwd: t3Dir, env: gitEnv })).status, 0);
    await runModes({ extraArgs: ["--base", outerBaseSha], withMd: true }, (mode, staleJsonRun, staleMdRun) => {
      assert.equal(staleJsonRun.status, 0, `${mode} stale inner checkout JSON failed: ${staleJsonRun.stderr}`);
      const staleReport = JSON.parse(staleJsonRun.stdout);
      assert.equal(staleReport.reviewSequencing.t3BoundaryDiscovery.status, "resolved");
      assert.deepEqual(
        staleReport.reviewSequencing.boundaryMatrices.map((m) => ({ id: m.id, matchedFiles: m.matchedFiles })),
        [
          {
            id: "secret-scrubbing-and-destination-binding",
            matchedFiles: ["t3code/packages/client-runtime/src/mcpServerForm.ts"],
          },
          {
            id: "trust-domain-draft-and-session-epoch",
            matchedFiles: ["t3code/apps/web/src/opengent/trustDomain.ts"],
          },
        ],
      );

      assert.equal(staleMdRun.status, 0, `${mode} stale inner checkout Markdown failed: ${staleMdRun.stderr}`);
      assert.match(staleMdRun.stdout, /`secret-scrubbing-and-destination-binding` \(t3code\/packages\/client-runtime\/src\/mcpServerForm\.ts\)/);
      assert.match(staleMdRun.stdout, /`trust-domain-draft-and-session-epoch` \(t3code\/apps\/web\/src\/opengent\/trustDomain\.ts\)/);
    });

    assert.equal(
      (await spawnAsync("git", ["update-index", "--cacheinfo", `160000,${t3IndexOnlySha},t3code`], { cwd: outerRepo, env: gitEnv })).status,
      0,
    );
    await awaitAllSettledOrThrow([
      runModes({ extraArgs: ["--base", outerBaseSha] }, (mode, idxJsonRun) => {
        assert.equal(idxJsonRun.status, 0, `${mode} staged outer index gitlink JSON failed: ${idxJsonRun.stderr}`);
        const idxReport = JSON.parse(idxJsonRun.stdout);
        assert.equal(idxReport.reviewSequencing.t3BoundaryDiscovery.status, "resolved");
        assert.deepEqual(
          idxReport.reviewSequencing.boundaryMatrices.map((m) => ({ id: m.id, matchedFiles: m.matchedFiles })),
          [
            {
              id: "parser-config-grammar",
              matchedFiles: ["t3code/packages/shared/src/cloneUrl.ts"],
            },
            {
              id: "secret-scrubbing-and-destination-binding",
              matchedFiles: ["t3code/packages/client-runtime/src/mcpServerForm.ts"],
            },
            {
              id: "trust-domain-draft-and-session-epoch",
              matchedFiles: ["t3code/apps/web/src/opengent/trustDomain.ts"],
            },
          ],
        );
      }),
      runModes({}, (_mode, idxNoBaseRun) => {
        const idxNoBaseJson = JSON.parse(idxNoBaseRun.stdout);
        assert.equal(idxNoBaseJson.reviewSequencing.t3BoundaryDiscovery.status, "resolved");
        assert.deepEqual(
          idxNoBaseJson.reviewSequencing.boundaryMatrices.map((m) => ({ id: m.id, matchedFiles: m.matchedFiles })),
          [
            {
              id: "parser-config-grammar",
              matchedFiles: ["t3code/packages/shared/src/cloneUrl.ts"],
            },
          ],
        );
      }),
    ]);

    const missingTargetSha = "deadbeefdeadbeefdeadbeefdeadbeefdeadbeef";
    assert.equal(
      (await spawnAsync("git", ["update-index", "--cacheinfo", `160000,${missingTargetSha},t3code`], { cwd: outerRepo, env: gitEnv })).status,
      0,
    );
    await runModes({ extraArgs: ["--base", outerBaseSha], withMd: true }, (_mode, missJsonRun, missMdRun) => {
      const missJson = JSON.parse(missJsonRun.stdout);
      assert.equal(missJson.reviewSequencing.t3BoundaryDiscovery.status, "unavailable");
      assert.match(missJson.reviewSequencing.t3BoundaryDiscovery.reason, /outer index gitlink.*not present in t3code submodule/);
      assert.match(missMdRun.stdout, /Submodule boundary-matrix discovery unavailable.*outer index gitlink/);
    });
  } finally {
    rmSync(work, { recursive: true, force: true });
  }
});

test("harness-audit t3code boundary discovery handles behind-main, explicit rollback, shallow unfetched, and deinitialized submodule states", async () => {
  const work = mkdtempSync(join(tmpdir(), "og-t3-closeout-behind-"));
  try {
    const fx = await setupT3CloseoutFixture(work);
    const { outerRepo, t3Dir, t3BaseSha, outerBaseSha, gitEnv, runModes } = fx;
    const { t3MergedSha, outerAdvancedMainSha } = await advanceT3MergedLeg1(fx);

    assert.equal(
      (await spawnAsync("git", ["checkout", "-q", "-b", "feat/behind-advanced-main", outerBaseSha], { cwd: outerRepo, env: gitEnv })).status,
      0,
    );
    assert.equal((await spawnAsync("git", ["checkout", "-q", "--detach", t3BaseSha], { cwd: t3Dir, env: gitEnv })).status, 0);
    assert.deepEqual(collectT3SubmoduleChangedFiles(outerRepo, { baseRef: outerAdvancedMainSha, env: cleanBaseEnv }), {
      status: "resolved",
      baselineRef: t3BaseSha,
      reason: null,
      files: [],
    });
    await runModes({ extraArgs: ["--base", outerAdvancedMainSha], withMd: true }, (_mode, behindCleanRun, behindCleanMdRun) => {
      const behindCleanJson = JSON.parse(behindCleanRun.stdout);
      assert.deepEqual(behindCleanJson.changedFiles, []);
      assert.deepEqual(behindCleanJson.preCloseoutSuites, []);
      assert.equal(behindCleanJson.reviewSequencing, null);
      assert.match(behindCleanMdRun.stdout, /^Changed files \(0\): <none>$/m);
      assert.equal(behindCleanMdRun.stdout.includes("Review & closeout sequencing"), false);
      assert.equal(behindCleanMdRun.stdout.includes("Post-review closeout suites"), false);
    });

    writeFileSync(join(outerRepo, "README.md"), "# behind advanced main\n");
    assert.equal((await spawnAsync("git", ["add", "README.md"], { cwd: outerRepo, env: gitEnv })).status, 0);
    assert.equal((await spawnAsync("git", ["commit", "-q", "-m", "docs-only-on-behind-branch"], { cwd: outerRepo, env: gitEnv })).status, 0);
    await runModes({ extraArgs: ["--base", outerAdvancedMainSha], withMd: true }, (_mode, behindDivergedRun, behindDivergedMdRun) => {
      const behindDivergedJson = JSON.parse(behindDivergedRun.stdout);
      assert.deepEqual(behindDivergedJson.changedFiles, ["README.md"]);
      assert.deepEqual(behindDivergedJson.preCloseoutSuites, []);
      assert.equal(behindDivergedJson.reviewSequencing, null);
      assert.match(behindDivergedMdRun.stdout, /^Changed files \(1\): README\.md$/m);
      assert.equal(behindDivergedMdRun.stdout.includes("Review & closeout sequencing"), false);
      assert.equal(behindDivergedMdRun.stdout.includes("Post-review closeout suites"), false);
    });

    assert.equal(
      (await spawnAsync("git", ["checkout", "-q", "-b", "chore/explicit-rollback", outerAdvancedMainSha], { cwd: outerRepo, env: gitEnv })).status,
      0,
    );
    assert.equal((await spawnAsync("git", ["checkout", "-q", "--detach", t3MergedSha], { cwd: t3Dir, env: gitEnv })).status, 0);
    assert.equal(
      (await spawnAsync("git", ["update-index", "--cacheinfo", `160000,${t3BaseSha},t3code`], { cwd: outerRepo, env: gitEnv })).status,
      0,
    );
    await runModes({}, (_mode, stagedRollbackRun) => {
      const stagedRollbackJson = JSON.parse(stagedRollbackRun.stdout);
      assert.deepEqual(
        stagedRollbackJson.reviewSequencing.boundaryMatrices.map((m) => m.id),
        ["secret-scrubbing-and-destination-binding", "trust-domain-draft-and-session-epoch"],
      );
    });
    assert.equal((await spawnAsync("git", ["commit", "-q", "-m", "explicit-t3-rollback"], { cwd: outerRepo, env: gitEnv })).status, 0);
    assert.equal((await spawnAsync("git", ["checkout", "-q", "--detach", t3BaseSha], { cwd: t3Dir, env: gitEnv })).status, 0);
    await runModes({ extraArgs: ["--base", outerAdvancedMainSha] }, (_mode, committedRollbackRun) => {
      const committedRollbackJson = JSON.parse(committedRollbackRun.stdout);
      assert.deepEqual(
        committedRollbackJson.reviewSequencing.boundaryMatrices.map((m) => m.id),
        ["secret-scrubbing-and-destination-binding", "trust-domain-draft-and-session-epoch"],
      );
    });

    assert.equal((await spawnAsync("git", ["checkout", "-q", "main"], { cwd: outerRepo, env: gitEnv })).status, 0);

    rmSync(t3Dir, { recursive: true, force: true });
    mkdirSync(join(t3Dir, "apps/server/src/workspace"), { recursive: true });
    assert.equal((await spawnAsync("git", ["init", "-q", "-b", "main"], { cwd: t3Dir, env: gitEnv })).status, 0);
    writeFileSync(join(t3Dir, "apps/server/src/shallow.ts"), "export const s = 1;\n");
    assert.equal((await spawnAsync("git", ["add", "."], { cwd: t3Dir, env: gitEnv })).status, 0);
    assert.equal((await spawnAsync("git", ["commit", "-q", "-m", "unfetched-shallow-head"], { cwd: t3Dir, env: gitEnv })).status, 0);
    writeFileSync(join(t3Dir, "apps/server/src/workspace/WorkspaceFolders.ts"), "export const wf = 1;\n");

    await runModes({ extraArgs: ["--base", outerBaseSha], withMd: true }, (mode, shallowJsonRun, shallowMdRun) => {
      assert.equal(shallowJsonRun.status, 0, `${mode} shallow JSON failed: ${shallowJsonRun.stderr}`);
      const shallowReport = JSON.parse(shallowJsonRun.stdout);
      assert.equal(shallowReport.reviewSequencing.t3BoundaryDiscovery.status, "unavailable");
      assert.equal(shallowReport.reviewSequencing.t3BoundaryDiscovery.baselineRef, t3BaseSha);
      assert.match(shallowReport.reviewSequencing.t3BoundaryDiscovery.reason, /not present in t3code submodule/);
      assert.deepEqual(
        shallowReport.reviewSequencing.boundaryMatrices.map((m) => m.id),
        ["parser-config-grammar", "path-symlink-cleanup-containment"],
      );

      assert.equal(shallowMdRun.status, 0, `${mode} shallow Markdown failed: ${shallowMdRun.stderr}`);
      assert.match(shallowMdRun.stdout, /Submodule boundary-matrix discovery unavailable.*not present in t3code submodule/);
      assert.match(shallowMdRun.stdout, /`parser-config-grammar` \(t3code\/apps\/server\/src\/workspace\/WorkspaceFolders\.ts\)/);
    });

    // 3) Unavailable baseline handling when t3code submodule is deinitialized: explicit baselineStatus='unavailable' + diagnostic.
    rmSync(t3Dir, { recursive: true, force: true });
    mkdirSync(t3Dir, { recursive: true });
    await runModes({ extraArgs: ["--base", outerBaseSha], withMd: true }, (_mode, uninitJsonRun, uninitMdRun) => {
      assert.equal(uninitJsonRun.status, 0, uninitJsonRun.stderr);
      const uninitReport = JSON.parse(uninitJsonRun.stdout);
      const uninitT3Suite = uninitReport.preCloseoutSuites.find((s) => s.id === "post-review-t3code-changed");
      assert.ok(uninitT3Suite);
      assert.equal(uninitT3Suite.baselineStatus, "unavailable");
      assert.equal(uninitT3Suite.baselineRef, t3BaseSha);
      assert.match(uninitT3Suite.baselineError, /not a valid git working tree|not initialized/);
      assert.equal(uninitT3Suite.command, `cd t3code && ./node_modules/.bin/vp run check:changed ${t3BaseSha} --compact`);
      assert.equal(uninitReport.reviewSequencing.t3BoundaryDiscovery.status, "unavailable");
      assert.match(uninitReport.reviewSequencing.t3BoundaryDiscovery.reason, /not a valid git working tree|not initialized/);

      assert.equal(uninitMdRun.status, 0, uninitMdRun.stderr);
      assert.match(uninitMdRun.stdout, /Submodule boundary-matrix discovery unavailable/);
    });
  } finally {
    rmSync(work, { recursive: true, force: true });
  }
});

test("harness-audit t3code boundary discovery handles diverged gitlink and shallow-clone fallback modes", async () => {
  const work = mkdtempSync(join(tmpdir(), "og-t3-closeout-diverged-"));
  try {
    const fx = await setupT3CloseoutFixture(work);
    const { outerRepo, t3Dir, t3BaseSha, outerBaseSha, gitEnv, runModes } = fx;

    assert.equal((await spawnAsync("git", ["checkout", "-q", "-b", "diverge-a", t3BaseSha], { cwd: t3Dir, env: gitEnv })).status, 0);
    mkdirSync(join(t3Dir, "apps/server/src/opengent"), { recursive: true });
    writeFileSync(join(t3Dir, "apps/server/src/opengent/filesystem.ts"), "export const fsGuard = 1;\n");
    assert.equal((await spawnAsync("git", ["add", "."], { cwd: t3Dir, env: gitEnv })).status, 0);
    assert.equal((await spawnAsync("git", ["commit", "-q", "-m", "t3-diverge-a"], { cwd: t3Dir, env: gitEnv })).status, 0);
    const t3DivergedASha = (await spawnAsync("git", ["rev-parse", "HEAD"], { cwd: t3Dir, env: gitEnv, encoding: "utf8" })).stdout.trim();

    assert.equal((await spawnAsync("git", ["checkout", "-q", "-b", "diverge-b", t3BaseSha], { cwd: t3Dir, env: gitEnv })).status, 0);
    mkdirSync(join(t3Dir, "apps/server/src/auth"), { recursive: true });
    writeFileSync(join(t3Dir, "apps/server/src/auth/PairingGrantStore.ts"), "export const pg = 1;\n");
    assert.equal((await spawnAsync("git", ["add", "."], { cwd: t3Dir, env: gitEnv })).status, 0);
    assert.equal((await spawnAsync("git", ["commit", "-q", "-m", "t3-diverge-b"], { cwd: t3Dir, env: gitEnv })).status, 0);
    const t3DivergedBSha = (await spawnAsync("git", ["rev-parse", "HEAD"], { cwd: t3Dir, env: gitEnv, encoding: "utf8" })).stdout.trim();

    assert.equal(
      (await spawnAsync("git", ["checkout", "-q", "-b", "chore/diverged-gitlink", outerBaseSha], { cwd: outerRepo, env: gitEnv })).status,
      0,
    );
    assert.equal(
      (await spawnAsync("git", ["update-index", "--cacheinfo", `160000,${t3DivergedASha},t3code`], { cwd: outerRepo, env: gitEnv })).status,
      0,
    );
    assert.equal((await spawnAsync("git", ["commit", "-q", "-m", "pin-diverge-a"], { cwd: outerRepo, env: gitEnv })).status, 0);
    const outerDivergedBaseSha = (await spawnAsync("git", ["rev-parse", "HEAD"], {
      cwd: outerRepo,
      env: gitEnv,
      encoding: "utf8",
    })).stdout.trim();

    assert.equal((await spawnAsync("git", ["checkout", "-q", "--detach", t3DivergedBSha], { cwd: t3Dir, env: gitEnv })).status, 0);
    await runModes({}, (_mode, unstagedDivergedRun) => {
      const unstagedDivergedJson = JSON.parse(unstagedDivergedRun.stdout);
      assert.deepEqual(
        unstagedDivergedJson.reviewSequencing.boundaryMatrices.map((m) => ({ id: m.id, matchedFiles: m.matchedFiles })),
        [
          {
            id: "trust-domain-draft-and-session-epoch",
            matchedFiles: ["t3code/apps/server/src/auth/PairingGrantStore.ts"],
          },
        ],
      );
    });

    assert.equal(
      (await spawnAsync("git", ["update-index", "--cacheinfo", `160000,${t3DivergedBSha},t3code`], { cwd: outerRepo, env: gitEnv })).status,
      0,
    );
    const expectedDivergedMatrices = [
      {
        id: "path-symlink-cleanup-containment",
        matchedFiles: ["t3code/apps/server/src/opengent/filesystem.ts"],
      },
      {
        id: "trust-domain-draft-and-session-epoch",
        matchedFiles: ["t3code/apps/server/src/auth/PairingGrantStore.ts"],
      },
    ];
    await runModes({ withMd: true }, (_mode, stagedDivergedRun, stagedDivergedMdRun) => {
      const stagedDivergedJson = JSON.parse(stagedDivergedRun.stdout);
      assert.deepEqual(
        stagedDivergedJson.reviewSequencing.boundaryMatrices.map((m) => ({ id: m.id, matchedFiles: m.matchedFiles })),
        expectedDivergedMatrices,
      );
      assert.match(stagedDivergedMdRun.stdout, /`path-symlink-cleanup-containment` \(t3code\/apps\/server\/src\/opengent\/filesystem\.ts\)/);
      assert.match(stagedDivergedMdRun.stdout, /`trust-domain-draft-and-session-epoch` \(t3code\/apps\/server\/src\/auth\/PairingGrantStore\.ts\)/);
    });

    assert.equal((await spawnAsync("git", ["commit", "-q", "-m", "switch-to-diverge-b"], { cwd: outerRepo, env: gitEnv })).status, 0);
    await runModes({ extraArgs: ["--base", outerDivergedBaseSha], withMd: true }, (_mode, committedDivergedRun, committedDivergedMdRun) => {
      const committedDivergedJson = JSON.parse(committedDivergedRun.stdout);
      assert.deepEqual(
        committedDivergedJson.reviewSequencing.boundaryMatrices.map((m) => ({ id: m.id, matchedFiles: m.matchedFiles })),
        expectedDivergedMatrices,
      );
      assert.match(committedDivergedMdRun.stdout, /`path-symlink-cleanup-containment` \(t3code\/apps\/server\/src\/opengent\/filesystem\.ts\)/);
      assert.match(committedDivergedMdRun.stdout, /`trust-domain-draft-and-session-epoch` \(t3code\/apps\/server\/src\/auth\/PairingGrantStore\.ts\)/);
    });

    const t3ShallowFile = join(t3Dir, ".git/shallow");
    writeFileSync(t3ShallowFile, `${t3DivergedASha}\n${t3DivergedBSha}\n`);
    assert.notEqual(
      (await spawnAsync("git", ["merge-base", t3DivergedASha, t3DivergedBSha], { cwd: t3Dir, env: gitEnv })).status,
      0,
      "shallow boundary precondition: common ancestor between diverged endpoints must be unavailable",
    );

    await runModes({ extraArgs: ["--base", outerDivergedBaseSha], withMd: true }, (_mode, shallowCommittedRun, shallowCommittedMdRun) => {
      const shallowCommittedJson = JSON.parse(shallowCommittedRun.stdout);
      assert.equal(shallowCommittedJson.reviewSequencing.t3BoundaryDiscovery.status, "resolved");
      assert.deepEqual(
        shallowCommittedJson.reviewSequencing.boundaryMatrices.map((m) => ({ id: m.id, matchedFiles: m.matchedFiles })),
        expectedDivergedMatrices,
      );
      assert.equal(shallowCommittedMdRun.stdout.includes("Submodule boundary-matrix discovery unavailable"), false);
      assert.match(shallowCommittedMdRun.stdout, /`path-symlink-cleanup-containment` \(t3code\/apps\/server\/src\/opengent\/filesystem\.ts\)/);
      assert.match(shallowCommittedMdRun.stdout, /`trust-domain-draft-and-session-epoch` \(t3code\/apps\/server\/src\/auth\/PairingGrantStore\.ts\)/);
    });

    assert.equal(
      (await spawnAsync("git", ["checkout", "-q", "-b", "chore/shallow-staged-gitlink", outerDivergedBaseSha], {
        cwd: outerRepo,
        env: gitEnv,
      })).status,
      0,
    );
    assert.equal((await spawnAsync("git", ["checkout", "-q", "--detach", t3DivergedBSha], { cwd: t3Dir, env: gitEnv })).status, 0);
    await runModes({}, (_mode, shallowImplicitRun) => {
      const shallowImplicitJson = JSON.parse(shallowImplicitRun.stdout);
      assert.equal(shallowImplicitJson.reviewSequencing.t3BoundaryDiscovery.status, "unavailable");
      assert.match(shallowImplicitJson.reviewSequencing.t3BoundaryDiscovery.reason, /cannot compute merge-base/);
    });

    assert.equal((await spawnAsync("git", ["checkout", "-q", "--detach", t3DivergedASha], { cwd: t3Dir, env: gitEnv })).status, 0);
    assert.equal(
      (await spawnAsync("git", ["update-index", "--cacheinfo", `160000,${t3DivergedBSha},t3code`], { cwd: outerRepo, env: gitEnv })).status,
      0,
    );
    await runModes({ withMd: true }, (_mode, shallowStagedRun, shallowStagedMdRun) => {
      const shallowStagedJson = JSON.parse(shallowStagedRun.stdout);
      assert.equal(shallowStagedJson.reviewSequencing.t3BoundaryDiscovery.status, "resolved");
      assert.deepEqual(
        shallowStagedJson.reviewSequencing.boundaryMatrices.map((m) => ({ id: m.id, matchedFiles: m.matchedFiles })),
        expectedDivergedMatrices,
      );
      assert.equal(shallowStagedMdRun.stdout.includes("Submodule boundary-matrix discovery unavailable"), false);
      assert.match(shallowStagedMdRun.stdout, /`path-symlink-cleanup-containment` \(t3code\/apps\/server\/src\/opengent\/filesystem\.ts\)/);
      assert.match(shallowStagedMdRun.stdout, /`trust-domain-draft-and-session-epoch` \(t3code\/apps\/server\/src\/auth\/PairingGrantStore\.ts\)/);
    });
  } finally {
    rmSync(work, { recursive: true, force: true });
  }
});

test("computeBoundaryMatrixClasses and computeReviewSequencingHint classify parser, containment, secret-binding, and trust-domain matrices", async () => {
  assert.deepEqual(computeBoundaryMatrixClasses([]), []);
  assert.deepEqual(computeBoundaryMatrixClasses(null), []);
  assert.deepEqual(computeBoundaryMatrixClasses(["docs/README.md"]), []);

  assert.deepEqual(
    computeBoundaryMatrixClasses([
      "t3code/apps/server/src/workspace/WorkspaceFolders.test.ts",
      "server/internal/oginit/cross_instance_secrets_test.go",
    ]),
    [],
  );
  const corsOnly = computeBoundaryMatrixClasses(["server/internal/gateway/cors_contract_test.go"]);
  assert.equal(corsOnly.length, 1);
  assert.equal(corsOnly[0].id, "parser-config-grammar");
  assert.deepEqual(corsOnly[0].matchedFiles, ["server/internal/gateway/cors_contract_test.go"]);

  const multi = computeBoundaryMatrixClasses([
    "./t3code/apps/server/src/workspace/WorkspaceFolders.ts",
    "t3code/apps/server/src/workspace/WorkspaceFolders.ts",
    "t3code/apps/server/src/opengent/WorkspaceFolders.ts",
    "t3code\\apps\\server\\src\\workspace\\WorkspaceFileSystem.ts",
    "server/internal/oginit/cross_instance_secrets.go",
    "t3code/apps/server/src/mcpServerSecrets.ts",
    "t3code/packages/client-runtime/src/mcpServerForm.ts",
    "t3code/apps/mobile-nitro/src/state/threadOutbox.logic.ts",
    "t3code/apps/web/src/lib/voiceRecordingStore.ts",
  ]);
  assert.deepEqual(
    multi.map((c) => c.id),
    [
      "parser-config-grammar",
      "path-symlink-cleanup-containment",
      "secret-scrubbing-and-destination-binding",
      "trust-domain-draft-and-session-epoch",
    ],
  );
  assert.deepEqual(multi[0].matchedFiles, [
    "t3code/apps/server/src/opengent/WorkspaceFolders.ts",
    "t3code/apps/server/src/workspace/WorkspaceFolders.ts",
  ]);
  assert.deepEqual(multi[1].matchedFiles, [
    "t3code/apps/server/src/opengent/WorkspaceFolders.ts",
    "t3code/apps/server/src/workspace/WorkspaceFileSystem.ts",
    "t3code/apps/server/src/workspace/WorkspaceFolders.ts",
  ]);
  assert.deepEqual(multi[2].matchedFiles, [
    "server/internal/oginit/cross_instance_secrets.go",
    "t3code/apps/server/src/mcpServerSecrets.ts",
    "t3code/packages/client-runtime/src/mcpServerForm.ts",
  ]);
  assert.deepEqual(multi[3].matchedFiles, [
    "t3code/apps/mobile-nitro/src/state/threadOutbox.logic.ts",
    "t3code/apps/web/src/lib/voiceRecordingStore.ts",
  ]);

  const inspectSeq = computeReviewSequencingHint(["server/internal/registry/inspect.go"]);
  assert.ok(inspectSeq && inspectSeq.triggered);
  assert.deepEqual(inspectSeq.triggers, ["boundary-matrix"]);
  assert.equal(inspectSeq.maxAutonomousReviewRounds, 2);
  assert.equal(inspectSeq.boundaryMatrices.length, 1);
  assert.equal(inspectSeq.boundaryMatrices[0].id, "parser-config-grammar");

  const literalPaths = getBoundaryMatrixLiteralPaths();
  assert.ok(literalPaths.length > 0);
  const liveT3Dir = join(repoRoot, "t3code");
  let t3Initialized = false;
  if (existsSync(liveT3Dir)) {
    const t3Top = await spawnAsync("git", ["-C", liveT3Dir, "rev-parse", "--show-toplevel"], {
      cwd: liveT3Dir,
      env: cleanBaseEnv,
      encoding: "utf8",
    });
    if (t3Top.status === 0 && t3Top.stdout.trim()) {
      try {
        t3Initialized = realpathSync(t3Top.stdout.trim()) === realpathSync(liveT3Dir);
      } catch {
        t3Initialized = false;
      }
    }
  }
  for (const relPath of literalPaths) {
    if (relPath.startsWith("t3code/")) {
      if (!t3Initialized) continue;
      const innerRel = relPath.slice("t3code/".length);
      assert.equal(existsSync(join(repoRoot, relPath)), true, `stale t3code literal path in BOUNDARY_MATRIX_RULES: ${relPath}`);
      const tracked = await spawnAsync("git", ["-C", liveT3Dir, "ls-files", "--error-unmatch", "--", innerRel], {
        cwd: liveT3Dir,
        env: cleanBaseEnv,
        encoding: "utf8",
      });
      assert.equal(tracked.status, 0, `untracked t3code literal path in BOUNDARY_MATRIX_RULES: ${relPath}`);
    } else {
      assert.equal(existsSync(join(repoRoot, relPath)), true, `stale repo literal path in BOUNDARY_MATRIX_RULES: ${relPath}`);
      const tracked = await spawnAsync("git", ["-C", repoRoot, "ls-files", "--error-unmatch", "--", relPath], {
        cwd: repoRoot,
        env: cleanBaseEnv,
        encoding: "utf8",
      });
      assert.equal(tracked.status, 0, `untracked repo literal path in BOUNDARY_MATRIX_RULES: ${relPath}`);
    }
  }
});

test("t3code-fast-check.sh narrows over-cap upstream-merge and large-branch diffs via --scope and runs calibrated Node i18n-check.ts", async () => {
  const work = mkdtempSync(join(tmpdir(), "og-t3-scope-i18n-"));
  const bash32Bin = existsSync("/bin/bash") ? "/bin/bash" : "bash";
  try {
    const outerRepo = join(work, "outer");
    const t3Dir = join(outerRepo, "t3code");
    const node26Bin = join(work, "mise/installs/node/26.15.1/bin");
    const oldNodeBin = join(work, "old-node/bin");
    const vpLog = join(work, "vp.log");
    const i18nLog = join(work, "i18n.log");
    const i18nExitFile = join(work, "i18n.exit");
    mkdirSync(join(outerRepo, "scripts"), { recursive: true });
    mkdirSync(join(t3Dir, "apps/server/src"), { recursive: true });
    mkdirSync(join(t3Dir, "apps/mobile/src/i18n/translations"), { recursive: true });
    mkdirSync(join(t3Dir, "packages/opengent-i18n/src"), { recursive: true });
    mkdirSync(join(t3Dir, "scripts"), { recursive: true });
    mkdirSync(join(t3Dir, "node_modules/.bin"), { recursive: true });
    mkdirSync(node26Bin, { recursive: true });
    mkdirSync(oldNodeBin, { recursive: true });

    writeFileSync(
      join(outerRepo, "scripts/t3code-fast-check.sh"),
      readFileSyncSafe(join(repoRoot, "scripts/t3code-fast-check.sh")),
      { mode: 0o755 },
    );
    writeFileSync(i18nExitFile, "0\n");

    writeFileSync(
      join(oldNodeBin, "node"),
      "#!/usr/bin/env bash\nif [ \"${1:-}\" = \"-p\" ]; then echo 22; exit 0; fi\necho v22.11.0\n",
      { mode: 0o755 },
    );
    writeFileSync(
      join(node26Bin, "node"),
      `#!/usr/bin/env bash
if [ "\${1:-}" = "-p" ]; then echo "26"; exit 0; fi
if [ "\${1:-}" = "-v" ]; then echo "v26.15.1"; exit 0; fi
exec ${JSON.stringify(process.execPath)} "$@"
`,
      { mode: 0o755 },
    );
    writeFileSync(
      join(t3Dir, "node_modules/.bin/vp"),
      `#!/usr/bin/env bash
line="vp"
for a in "$@"; do
  line="$line [$a]"
done
printf '%s\\n' "$line" >> "${vpLog}"
exit 0
`,
      { mode: 0o755 },
    );
    writeFileSync(
      join(t3Dir, "scripts/i18n-check.ts"),
      `const fs = require("node:fs");
fs.appendFileSync(${JSON.stringify(i18nLog)}, JSON.stringify({
  nodePath: process.env.NODE_PATH ?? null,
  opengentRemote: process.env.OPENGENT_REMOTE ?? null,
}) + "\\n");
process.exit(Number(fs.readFileSync(${JSON.stringify(i18nExitFile)}, "utf8").trim()));
`,
    );

    const sysPathOnly = (process.env.PATH || "")
      .split(":")
      .filter((seg) => seg === "/usr/bin" || seg === "/bin" || seg === "/usr/sbin" || seg === "/sbin" || seg.includes("git"))
      .join(":");
    const testEnv = {
      ...cleanBaseEnv,
      PATH: `${oldNodeBin}:${sysPathOnly}`,
      MISE_DATA_DIR: join(work, "mise"),
      NVM_DIR: join(work, "empty-nvm"),
      HOME: join(work, "empty-home"),
      T3_NODE26_BIN: "",
      NODE_PATH: "/stale/node_path",
      OPENGENT_REMOTE: "1",
    };
    const gitEnv = {
      ...cleanBaseEnv,
      GIT_AUTHOR_NAME: "test",
      GIT_AUTHOR_EMAIL: "test@example.com",
      GIT_COMMITTER_NAME: "test",
      GIT_COMMITTER_EMAIL: "test@example.com",
    };

    await awaitAllSettledOrThrow(
      [
        ["--scope"],
        ["--scope", "bogus"],
        ["--scope", "--dry-run"],
        ["--scope", "worktree", "--", "apps/server/src/fork.ts"],
        ["--scope", "post-merge", "--", "apps/server/src/fork.ts"],
        ["--scope", "full", "--", "apps/server/src/fork.ts"],
      ].map(async (badArgs) => {
        const badRes = await spawnAsync(bash32Bin, ["scripts/t3code-fast-check.sh", "--t3-dir", t3Dir, ...badArgs], {
          cwd: outerRepo,
          env: testEnv,
          encoding: "utf8",
        });
        assert.equal(badRes.status, EXIT_BLOCKED, `bad args ${JSON.stringify(badArgs)} must return BLOCKED (2): ${badRes.stderr}`);
      }),
    );

    assert.equal((await spawnAsync("git", ["init", "-q", "-b", "main"], { cwd: t3Dir, env: gitEnv })).status, 0);
    writeFileSync(join(t3Dir, "apps/server/src/fork.ts"), "export const fork = 1;\n");
    writeFileSync(join(t3Dir, "apps/server/src/fork.test.ts"), "export {};\n");
    writeFileSync(join(t3Dir, "apps/mobile/src/i18n/translations/zh.json"), "{\"ok\":\"1\"}\n");
    writeFileSync(join(t3Dir, "apps/mobile/src/i18n/translations/de.json"), "{\"ok\":\"1\"}\n");
    assert.equal((await spawnAsync("git", ["add", "."], { cwd: t3Dir, env: gitEnv })).status, 0);
    assert.equal((await spawnAsync("git", ["commit", "-q", "-m", "common-ancestor"], { cwd: t3Dir, env: gitEnv })).status, 0);

    assert.equal((await spawnAsync("git", ["checkout", "-q", "-b", "upstream-main"], { cwd: t3Dir, env: gitEnv })).status, 0);
    for (let i = 0; i < 3; i++) {
      writeFileSync(join(t3Dir, `apps/server/src/up_a_${i}.ts`), `export const a${i} = ${i};\n`);
    }
    assert.equal((await spawnAsync("git", ["add", "."], { cwd: t3Dir, env: gitEnv })).status, 0);
    assert.equal((await spawnAsync("git", ["commit", "-q", "-m", "upstream-a"], { cwd: t3Dir, env: gitEnv })).status, 0);
    const upASha = (await spawnAsync("git", ["rev-parse", "HEAD"], { cwd: t3Dir, env: gitEnv, encoding: "utf8" })).stdout.trim();

    assert.equal((await spawnAsync("git", ["checkout", "-q", "-b", "upstream-pr", "HEAD~1"], { cwd: t3Dir, env: gitEnv })).status, 0);
    for (let i = 0; i < 3; i++) {
      writeFileSync(join(t3Dir, `apps/server/src/up_b_${i}.ts`), `export const b${i} = ${i};\n`);
    }
    assert.equal((await spawnAsync("git", ["add", "."], { cwd: t3Dir, env: gitEnv })).status, 0);
    assert.equal((await spawnAsync("git", ["commit", "-q", "-m", "upstream-b"], { cwd: t3Dir, env: gitEnv })).status, 0);
    assert.equal((await spawnAsync("git", ["checkout", "-q", "upstream-main"], { cwd: t3Dir, env: gitEnv })).status, 0);
    assert.equal(
      (await spawnAsync("git", ["merge", "-q", "--no-ff", "upstream-pr", "-m", "upstream-internal-merge"], { cwd: t3Dir, env: gitEnv })).status,
      0,
    );
    writeFileSync(join(t3Dir, "apps/server/src/up_post_u.ts"), "export const postU = 1;\n");
    assert.equal((await spawnAsync("git", ["add", "."], { cwd: t3Dir, env: gitEnv })).status, 0);
    assert.equal((await spawnAsync("git", ["commit", "-q", "-m", "upstream-head"], { cwd: t3Dir, env: gitEnv })).status, 0);
    const upstreamHeadSha = (await spawnAsync("git", ["rev-parse", "HEAD"], { cwd: t3Dir, env: gitEnv, encoding: "utf8" })).stdout.trim();
    assert.notEqual(upASha, upstreamHeadSha);

    assert.equal((await spawnAsync("git", ["checkout", "-q", "main"], { cwd: t3Dir, env: gitEnv })).status, 0);
    writeFileSync(join(t3Dir, "apps/server/src/fork_only.ts"), "export const forkOnly = 1;\n");
    assert.equal((await spawnAsync("git", ["add", "."], { cwd: t3Dir, env: gitEnv })).status, 0);
    assert.equal((await spawnAsync("git", ["commit", "-q", "-m", "fork-base"], { cwd: t3Dir, env: gitEnv })).status, 0);
    const forkBaseSha = (await spawnAsync("git", ["rev-parse", "HEAD"], { cwd: t3Dir, env: gitEnv, encoding: "utf8" })).stdout.trim();

    assert.equal((await spawnAsync("git", ["init", "-q", "-b", "main"], { cwd: outerRepo, env: gitEnv })).status, 0);
    assert.equal((await spawnAsync("git", ["add", "scripts/t3code-fast-check.sh"], { cwd: outerRepo, env: gitEnv })).status, 0);
    assert.equal(
      (await spawnAsync("git", ["update-index", "--add", "--cacheinfo", `160000,${forkBaseSha},t3code`], { cwd: outerRepo, env: gitEnv })).status,
      0,
    );
    assert.equal((await spawnAsync("git", ["commit", "-q", "-m", "outer-init"], { cwd: outerRepo, env: gitEnv })).status, 0);

    const postMergeNoBase = await spawnAsync(bash32Bin, ["scripts/t3code-fast-check.sh", "--scope", "post-merge"], {
      cwd: outerRepo,
      env: testEnv,
      encoding: "utf8",
    });
    assert.equal(postMergeNoBase.status, 3, "post-merge without diverged base must return NOT_RUN (3)");

    assert.equal((await spawnAsync("git", ["checkout", "-q", "-b", "chore/merge-upstream", forkBaseSha], { cwd: t3Dir, env: gitEnv })).status, 0);
    assert.equal(
      (await spawnAsync("git", ["merge", "-q", "--no-ff", upstreamHeadSha, "-m", "merge-upstream"], { cwd: t3Dir, env: gitEnv })).status,
      0,
    );

    const cleanMergeRes = await spawnAsync(bash32Bin, ["scripts/t3code-fast-check.sh", "--max-files", "4"], {
      cwd: outerRepo,
      env: testEnv,
      encoding: "utf8",
    });
    assert.equal(cleanMergeRes.status, 3, `clean Rev 0 merge over cap must return NOT_RUN (3): ${cleanMergeRes.stdout}`);
    assert.match(cleanMergeRes.stdout, new RegExp(`vp run check:changed ${forkBaseSha} --compact`));

    writeFileSync(vpLog, "");
    writeFileSync(i18nLog, "");
    writeFileSync(join(t3Dir, "apps/server/src/fork.ts"), "export const fork = 2;\n");
    writeFileSync(join(t3Dir, "packages/opengent-i18n/src/errorCodes.ts"), "export const code = 'E1';\n");

    const dryNarrowed = await spawnAsync(bash32Bin, ["scripts/t3code-fast-check.sh", "--max-files", "4", "--dry-run"], {
      cwd: outerRepo,
      env: testEnv,
      encoding: "utf8",
    });
    assert.equal(dryNarrowed.status, 0, `dry-run post-merge narrowing failed: ${dryNarrowed.stderr}`);
    assert.match(dryNarrowed.stdout, /narrowing inner-loop check to 2 post-merge file\(s\)/);
    assert.match(dryNarrowed.stdout, /scope=post-merge\([0-9a-f]{10},2\/9\) i18n=1/);
    assert.match(dryNarrowed.stdout, /\[dry-run\] node \.\/scripts\/i18n-check\.ts/);

    assert.equal((await spawnAsync("git", ["add", "."], { cwd: t3Dir, env: gitEnv })).status, 0);
    assert.equal((await spawnAsync("git", ["commit", "-q", "-m", "rev1-fix"], { cwd: t3Dir, env: gitEnv })).status, 0);

    const rev1Run = await spawnAsync(bash32Bin, ["scripts/t3code-fast-check.sh", "--max-files", "4"], {
      cwd: outerRepo,
      env: testEnv,
      encoding: "utf8",
    });
    assert.equal(rev1Run.status, 0, `Rev 1 narrowed run failed: ${rev1Run.stderr}\n${rev1Run.stdout}`);
    const rev1Vp = readFileSyncSafe(vpLog);
    assert.match(rev1Vp, /\[\.\/apps\/server\/src\/fork\.ts\]/);
    assert.match(rev1Vp, /\[\.\/packages\/opengent-i18n\/src\/errorCodes\.ts\]/);
    assert.match(rev1Vp, /\[\.\/apps\/server\/src\/fork\.test\.ts\]/, "colocated fork.test.ts must execute");
    assert.equal(rev1Vp.includes("up_a_0.ts"), false, "unchanged upstream files must not run in narrowed post-merge check");
    const i18nEntry = JSON.parse(readFileSyncSafe(i18nLog).trim());
    assert.equal(i18nEntry.nodePath, null, "NODE_PATH must be cleared for i18n-check.ts");
    assert.equal(i18nEntry.opengentRemote, null, "OPENGENT_REMOTE must be cleared for i18n-check.ts");

    writeFileSync(i18nLog, "");
    const noI18nRun = await spawnAsync(bash32Bin, ["scripts/t3code-fast-check.sh", "--max-files", "4", "--no-i18n-check"], {
      cwd: outerRepo,
      env: testEnv,
      encoding: "utf8",
    });
    assert.equal(noI18nRun.status, 0);
    assert.equal(readFileSyncSafe(i18nLog), "", "--no-i18n-check must skip i18n-check.ts");

    writeFileSync(i18nExitFile, "2\n");
    const i18nFailRun = await spawnAsync(bash32Bin, ["scripts/t3code-fast-check.sh", "--max-files", "4"], {
      cwd: outerRepo,
      env: testEnv,
      encoding: "utf8",
    });
    assert.equal(i18nFailRun.status, 1, "i18n-check.ts exit 2 must map to FAIL (1), not BLOCKED (2)");
    writeFileSync(i18nExitFile, "0\n");

    const fullScopeRun = await spawnAsync(bash32Bin, ["scripts/t3code-fast-check.sh", "--max-files", "4", "--scope", "full"], {
      cwd: outerRepo,
      env: testEnv,
      encoding: "utf8",
    });
    assert.equal(fullScopeRun.status, 3, "--scope full over cap must return NOT_RUN (3)");

    writeFileSync(vpLog, "");
    writeFileSync(i18nLog, "");
    rmSync(join(t3Dir, "apps/mobile/src/i18n/translations/de.json"));
    const deletedI18nRun = await spawnAsync(bash32Bin, ["scripts/t3code-fast-check.sh", "--scope", "worktree"], {
      cwd: outerRepo,
      env: testEnv,
      encoding: "utf8",
    });
    assert.equal(deletedI18nRun.status, 0, `deleted translation JSON must run i18n-check.ts: ${deletedI18nRun.stderr}`);
    assert.equal(readFileSyncSafe(vpLog), "", "no fmt/lint/test files on deleted JSON");
    assert.notEqual(readFileSyncSafe(i18nLog), "", "deleted translation JSON must invoke i18n-check.ts");
    assert.equal((await spawnAsync("git", ["checkout", "-q", "--", "apps/mobile/src/i18n/translations/de.json"], { cwd: t3Dir, env: gitEnv })).status, 0);

    assert.equal((await spawnAsync("git", ["checkout", "-q", "main"], { cwd: t3Dir, env: gitEnv })).status, 0);
    writeFileSync(join(t3Dir, "apps/server/src/main_advance.ts"), "export const mainAdv = 1;\n");
    assert.equal((await spawnAsync("git", ["add", "."], { cwd: t3Dir, env: gitEnv })).status, 0);
    assert.equal((await spawnAsync("git", ["commit", "-q", "-m", "main-advance"], { cwd: t3Dir, env: gitEnv })).status, 0);
    const forkBase2Sha = (await spawnAsync("git", ["rev-parse", "HEAD"], { cwd: t3Dir, env: gitEnv, encoding: "utf8" })).stdout.trim();

    assert.equal((await spawnAsync("git", ["checkout", "-q", "chore/merge-upstream"], { cwd: t3Dir, env: gitEnv })).status, 0);
    writeFileSync(vpLog, "");
    const divergedMainRun = await spawnAsync(
      bash32Bin,
      ["scripts/t3code-fast-check.sh", "--base", forkBase2Sha, "--max-files", "4"],
      { cwd: outerRepo, env: testEnv, encoding: "utf8" },
    );
    assert.equal(
      divergedMainRun.status,
      0,
      `diverged --base main (advanced after M1) must still narrow to post-M1 edits: ${divergedMainRun.stderr}\n${divergedMainRun.stdout}`,
    );
    assert.match(readFileSyncSafe(vpLog), /\[\.\/apps\/server\/src\/fork\.ts\]/);
    assert.equal(readFileSyncSafe(vpLog).includes("up_a_0.ts"), false);

    assert.equal((await spawnAsync("git", ["checkout", "-q", "-b", "topic/local-helper"], { cwd: t3Dir, env: gitEnv })).status, 0);
    writeFileSync(join(t3Dir, "apps/server/src/topic_only.ts"), "export const topic = 1;\n");
    assert.equal((await spawnAsync("git", ["add", "."], { cwd: t3Dir, env: gitEnv })).status, 0);
    assert.equal((await spawnAsync("git", ["commit", "-q", "-m", "topic-commit"], { cwd: t3Dir, env: gitEnv })).status, 0);

    assert.equal((await spawnAsync("git", ["checkout", "-q", "chore/merge-upstream"], { cwd: t3Dir, env: gitEnv })).status, 0);
    writeFileSync(join(t3Dir, "apps/server/src/pre_topic_mainline.ts"), "export const preTopic = 1;\n");
    assert.equal((await spawnAsync("git", ["add", "."], { cwd: t3Dir, env: gitEnv })).status, 0);
    assert.equal((await spawnAsync("git", ["commit", "-q", "-m", "pre-topic-mainline"], { cwd: t3Dir, env: gitEnv })).status, 0);
    assert.equal(
      (await spawnAsync("git", ["merge", "-q", "--no-ff", "topic/local-helper", "-m", "local-topic-merge"], { cwd: t3Dir, env: gitEnv })).status,
      0,
    );

    for (const extraArgs of [
      ["--base", forkBase2Sha, "--max-files", "5"],
      ["--base", forkBase2Sha, "--scope", "post-merge", "--max-files", "5"],
      ["--base", forkBase2Sha.slice(0, 10), "--scope", "post-merge", "--max-files", "5"],
      ["--base", forkBaseSha, "--max-files", "5"],
    ]) {
      writeFileSync(vpLog, "");
      const topicMergeRun = await spawnAsync(bash32Bin, ["scripts/t3code-fast-check.sh", ...extraArgs], {
        cwd: outerRepo,
        env: testEnv,
        encoding: "utf8",
      });
      assert.equal(
        topicMergeRun.status,
        0,
        `topic merge after M1 failed for ${JSON.stringify(extraArgs)}: ${topicMergeRun.stderr}\n${topicMergeRun.stdout}`,
      );
      const topicVp = readFileSyncSafe(vpLog);
      assert.match(topicVp, /\[\.\/apps\/server\/src\/fork\.ts\]/);
      assert.match(topicVp, /\[\.\/packages\/opengent-i18n\/src\/errorCodes\.ts\]/);
      assert.match(topicVp, /\[\.\/apps\/server\/src\/topic_only\.ts\]/);
      assert.match(topicVp, /\[\.\/apps\/server\/src\/pre_topic_mainline\.ts\]/);
      assert.equal(topicVp.includes("up_a_0.ts"), false);
    }

    assert.equal(
      (await spawnAsync("git", ["merge", "-q", "--no-ff", forkBase2Sha, "-m", "merge-updated-main"], { cwd: t3Dir, env: gitEnv })).status,
      0,
    );
    writeFileSync(join(t3Dir, "apps/server/src/rev3_only.ts"), "export const rev3 = 1;\n");
    assert.equal((await spawnAsync("git", ["add", "."], { cwd: t3Dir, env: gitEnv })).status, 0);
    assert.equal((await spawnAsync("git", ["commit", "-q", "-m", "rev3-fix"], { cwd: t3Dir, env: gitEnv })).status, 0);

    writeFileSync(vpLog, "");
    const secondParentRun = await spawnAsync(
      bash32Bin,
      ["scripts/t3code-fast-check.sh", "--base", forkBase2Sha, "--max-files", "4"],
      { cwd: outerRepo, env: testEnv, encoding: "utf8" },
    );
    assert.equal(secondParentRun.status, 0, `second-parent main merge narrowing failed: ${secondParentRun.stderr}`);
    assert.match(readFileSyncSafe(vpLog), /\[\.\/apps\/server\/src\/rev3_only\.ts\]/);
    assert.equal(readFileSyncSafe(vpLog).includes("fork.ts"), false, "pre-M2 Rev 1 files must not be re-included after M2");

    for (let i = 0; i < 5; i++) {
      writeFileSync(join(t3Dir, `apps/server/src/pm_over_${i}.ts`), `export const pm${i} = ${i};\n`);
    }
    assert.equal((await spawnAsync("git", ["add", "."], { cwd: t3Dir, env: gitEnv })).status, 0);
    assert.equal((await spawnAsync("git", ["commit", "-q", "-m", "post-merge-over-cap"], { cwd: t3Dir, env: gitEnv })).status, 0);

    const overPostMergeClean = await spawnAsync(
      bash32Bin,
      ["scripts/t3code-fast-check.sh", "--base", forkBase2Sha, "--max-files", "4"],
      { cwd: outerRepo, env: testEnv, encoding: "utf8" },
    );
    assert.equal(overPostMergeClean.status, 3, "over-cap post-merge with clean worktree must return NOT_RUN (3)");

    writeFileSync(vpLog, "");
    writeFileSync(join(t3Dir, "apps/server/src/active_edit.ts"), "export const active = 1;\n");
    const tier2CascadeRun = await spawnAsync(
      bash32Bin,
      ["scripts/t3code-fast-check.sh", "--base", forkBase2Sha, "--max-files", "4"],
      { cwd: outerRepo, env: testEnv, encoding: "utf8" },
    );
    assert.equal(tier2CascadeRun.status, 0, `Tier 2 worktree cascade failed: ${tier2CascadeRun.stderr}`);
    assert.match(tier2CascadeRun.stdout, /narrowing inner-loop check to 1 active worktree file\(s\)/);
    assert.match(readFileSyncSafe(vpLog), /\[\.\/apps\/server\/src\/active_edit\.ts\]/);
    assert.equal(readFileSyncSafe(vpLog).includes("pm_over_0.ts"), false);
    rmSync(join(t3Dir, "apps/server/src/active_edit.ts"));

    assert.equal((await spawnAsync("git", ["checkout", "-q", "-b", "reverse-merge", upstreamHeadSha], { cwd: t3Dir, env: gitEnv })).status, 0);
    assert.equal(
      (await spawnAsync("git", ["merge", "-q", "--no-ff", forkBaseSha, "-m", "reverse-parent-merge"], { cwd: t3Dir, env: gitEnv })).status,
      0,
    );
    const reverseCleanRes = await spawnAsync(
      bash32Bin,
      ["scripts/t3code-fast-check.sh", "--base", forkBaseSha, "--max-files", "4"],
      { cwd: outerRepo, env: testEnv, encoding: "utf8" },
    );
    assert.equal(reverseCleanRes.status, 3, "clean reverse-parent merge must return NOT_RUN (3)");

    assert.equal((await spawnAsync("git", ["checkout", "-q", "-b", "upstream-only-branch", upstreamHeadSha], { cwd: t3Dir, env: gitEnv })).status, 0);
    const upstreamOnlyRes = await spawnAsync(
      bash32Bin,
      ["scripts/t3code-fast-check.sh", "--base", forkBaseSha, "--max-files", "4"],
      { cwd: outerRepo, env: testEnv, encoding: "utf8" },
    );
    assert.equal(upstreamOnlyRes.status, 3, "internal upstream merge U not incorporating forkBaseSha must return NOT_RUN (3)");

    const checkerPath = join(t3Dir, "scripts/i18n-check.ts");
    const savedCheckerSrc = readFileSyncSafe(checkerPath);

    rmSync(checkerPath, { force: true });
    writeFileSync(vpLog, "");
    writeFileSync(i18nLog, "");
    const missingCheckerRes = await spawnAsync(
      bash32Bin,
      ["scripts/t3code-fast-check.sh", "--", "apps/mobile/src/i18n/translations/zh.json"],
      { cwd: outerRepo, env: testEnv, encoding: "utf8" },
    );
    assert.equal(missingCheckerRes.status, EXIT_BLOCKED, `missing checker must return BLOCKED (2): ${missingCheckerRes.stdout}`);
    assert.match(missingCheckerRes.stderr, /required i18n checker .* is missing or not a regular file/);
    assert.equal(readFileSyncSafe(vpLog), "", "missing checker must block before vp fmt runs");

    const deletedCheckerWorktreeRes = await spawnAsync(bash32Bin, ["scripts/t3code-fast-check.sh", "--scope", "worktree"], {
      cwd: outerRepo,
      env: testEnv,
      encoding: "utf8",
    });
    assert.equal(deletedCheckerWorktreeRes.status, EXIT_BLOCKED);
    assert.equal(readFileSyncSafe(vpLog), "");

    const optOutMissingCheckerRes = await spawnAsync(
      bash32Bin,
      ["scripts/t3code-fast-check.sh", "--no-i18n-check", "--", "apps/mobile/src/i18n/translations/zh.json"],
      { cwd: outerRepo, env: testEnv, encoding: "utf8" },
    );
    assert.equal(optOutMissingCheckerRes.status, 0, `--no-i18n-check must preserve explicit opt-out: ${optOutMissingCheckerRes.stderr}`);
    assert.match(readFileSyncSafe(vpLog), /\[\.\/apps\/mobile\/src\/i18n\/translations\/zh\.json\]/);

    mkdirSync(checkerPath, { recursive: true });
    writeFileSync(vpLog, "");
    const dirCheckerRes = await spawnAsync(
      bash32Bin,
      ["scripts/t3code-fast-check.sh", "--", "apps/mobile/src/i18n/translations/zh.json"],
      { cwd: outerRepo, env: testEnv, encoding: "utf8" },
    );
    assert.equal(dirCheckerRes.status, EXIT_BLOCKED, "directory at scripts/i18n-check.ts must return BLOCKED (2)");
    assert.equal(readFileSyncSafe(vpLog), "");
    rmSync(checkerPath, { recursive: true, force: true });

    if (process.platform !== "win32") {
      symlinkSync("./nonexistent-in-tree-checker.ts", checkerPath);
      writeFileSync(vpLog, "");
      const danglingInTreeRes = await spawnAsync(
        bash32Bin,
        ["scripts/t3code-fast-check.sh", "--", "apps/mobile/src/i18n/translations/zh.json"],
        { cwd: outerRepo, env: testEnv, encoding: "utf8" },
      );
      assert.equal(danglingInTreeRes.status, EXIT_BLOCKED, "dangling in-tree checker symlink must return BLOCKED (2)");
      assert.match(danglingInTreeRes.stderr, /required i18n checker .* is missing or not a regular file/);
      assert.equal(readFileSyncSafe(vpLog), "");
      rmSync(checkerPath, { force: true });

      const outsideI18n = join(work, "outside-i18n.ts");
      writeFileSync(outsideI18n, `require("node:fs").appendFileSync(${JSON.stringify(i18nLog)}, "escaped\\n");\n`);
      const hopLink = join(t3Dir, "scripts/i18n-hop.ts");
      symlinkSync("../../outside-i18n.ts", hopLink);
      symlinkSync("./i18n-hop.ts", checkerPath);
      writeFileSync(vpLog, "");
      writeFileSync(i18nLog, "");
      const chainedEscRes = await spawnAsync(
        bash32Bin,
        ["scripts/t3code-fast-check.sh", "--", "apps/mobile/src/i18n/translations/zh.json"],
        { cwd: outerRepo, env: testEnv, encoding: "utf8" },
      );
      assert.equal(chainedEscRes.status, EXIT_BLOCKED, "chained escaping symlink on checker must return BLOCKED (2)");
      assert.match(chainedEscRes.stderr, /refusing path escaping .* via symlink/);
      assert.equal(readFileSyncSafe(vpLog), "", "chained escaping checker must block before vp execution");
      assert.equal(readFileSyncSafe(i18nLog), "", "chained escaping checker must never execute");
      rmSync(checkerPath, { force: true });
      rmSync(hopLink, { force: true });

      const outsideScriptsDir = join(work, "outside-scripts-dir");
      mkdirSync(outsideScriptsDir, { recursive: true });
      writeFileSync(
        join(outsideScriptsDir, "i18n-check.ts"),
        `require("node:fs").appendFileSync(${JSON.stringify(i18nLog)}, "parent-escaped\\n");\n`,
      );
      rmSync(join(t3Dir, "scripts"), { recursive: true, force: true });
      symlinkSync(outsideScriptsDir, join(t3Dir, "scripts"));
      writeFileSync(vpLog, "");
      writeFileSync(i18nLog, "");
      const parentEscRes = await spawnAsync(
        bash32Bin,
        ["scripts/t3code-fast-check.sh", "--", "apps/mobile/src/i18n/translations/zh.json"],
        { cwd: outerRepo, env: testEnv, encoding: "utf8" },
      );
      assert.equal(parentEscRes.status, EXIT_BLOCKED, "parent-directory escaping symlink on scripts/ must return BLOCKED (2)");
      assert.match(parentEscRes.stderr, /refusing path escaping .* via symlink/);
      assert.equal(readFileSyncSafe(vpLog), "", "parent-dir escaping checker must block before vp execution");
      assert.equal(readFileSyncSafe(i18nLog), "", "parent-dir escaping checker must never execute");
      rmSync(join(t3Dir, "scripts"), { recursive: true, force: true });
      mkdirSync(join(t3Dir, "scripts"), { recursive: true });
    }
    writeFileSync(checkerPath, savedCheckerSrc);
  } finally {
    rmSync(work, { recursive: true, force: true });
  }
});

function readFileSyncSafe(p) {
  try {
    return readFileSync(p, "utf8");
  } catch {
    return "";
  }
}

test("buildT3codePreflightCheck and resolveT3CloseoutBaseline resolve baseRef gitlink via outer merge-base", async () => {
  const work = mkdtempSync(join(tmpdir(), "og-t3-mb-baseline-"));
  const gitEnv = sanitizedGitEnv(process.env);
  try {
    const outerRepo = join(work, "outer");
    const t3Dir = join(outerRepo, "t3code");
    const remoteT3 = join(work, "remote-t3");
    mkdirSync(t3Dir, { recursive: true });
    mkdirSync(remoteT3, { recursive: true });

    const initRepo = async (dir) => {
      assert.equal((await spawnAsync("git", ["init", "-q", "-b", "main"], { cwd: dir, env: gitEnv })).status, 0);
      assert.equal((await spawnAsync("git", ["config", "user.email", "t@og.local"], { cwd: dir, env: gitEnv })).status, 0);
      assert.equal((await spawnAsync("git", ["config", "user.name", "Test"], { cwd: dir, env: gitEnv })).status, 0);
    };

    await initRepo(t3Dir);
    writeFileSync(join(t3Dir, "a.ts"), "export const a = 1;\n");
    assert.equal((await spawnAsync("git", ["add", "a.ts"], { cwd: t3Dir, env: gitEnv })).status, 0);
    assert.equal((await spawnAsync("git", ["commit", "-q", "-m", "t3-mb"], { cwd: t3Dir, env: gitEnv })).status, 0);
    const t3MbSha = (await spawnAsync("git", ["rev-parse", "HEAD"], { cwd: t3Dir, env: gitEnv, encoding: "utf8" })).stdout.trim();

    // Create an unfetched t3code commit strictly in remoteT3 so outer baseRef points to a gitlink missing locally.
    await initRepo(remoteT3);
    writeFileSync(join(remoteT3, "b.ts"), "export const b = 2;\n");
    assert.equal((await spawnAsync("git", ["add", "b.ts"], { cwd: remoteT3, env: gitEnv })).status, 0);
    assert.equal((await spawnAsync("git", ["commit", "-q", "-m", "t3-remote-new"], { cwd: remoteT3, env: gitEnv })).status, 0);
    const t3NewSha = (await spawnAsync("git", ["rev-parse", "HEAD"], { cwd: remoteT3, env: gitEnv, encoding: "utf8" })).stdout.trim();
    assert.notEqual(t3NewSha, t3MbSha);

    await initRepo(outerRepo);
    mkdirSync(join(outerRepo, "scripts"), { recursive: true });
    writeFileSync(join(outerRepo, "scripts/t3code-fast-check.sh"), readFileSync(join(repoRoot, "scripts/t3code-fast-check.sh")), { mode: 0o755 });
    writeFileSync(join(outerRepo, "README.md"), "base\n");
    assert.equal((await spawnAsync("git", ["add", "scripts/t3code-fast-check.sh", "README.md"], { cwd: outerRepo, env: gitEnv })).status, 0);
    assert.equal((await spawnAsync("git", ["update-index", "--add", "--cacheinfo", `160000,${t3MbSha},t3code`], { cwd: outerRepo, env: gitEnv })).status, 0);
    assert.equal((await spawnAsync("git", ["commit", "-q", "-m", "outer-mb"], { cwd: outerRepo, env: gitEnv })).status, 0);
    const outerMbSha = (await spawnAsync("git", ["rev-parse", "HEAD"], { cwd: outerRepo, env: gitEnv, encoding: "utf8" })).stdout.trim();

    // Advance divergent base branch to point at unfetched t3NewSha.
    assert.equal((await spawnAsync("git", ["checkout", "-q", "-b", "upstream-main"], { cwd: outerRepo, env: gitEnv })).status, 0);
    assert.equal((await spawnAsync("git", ["update-index", "--cacheinfo", `160000,${t3NewSha},t3code`], { cwd: outerRepo, env: gitEnv })).status, 0);
    assert.equal((await spawnAsync("git", ["commit", "-q", "-m", "outer-base-advanced"], { cwd: outerRepo, env: gitEnv })).status, 0);

    // Move feature branch off outerMbSha with a local commit.
    assert.equal((await spawnAsync("git", ["checkout", "-q", "main"], { cwd: outerRepo, env: gitEnv })).status, 0);
    writeFileSync(join(outerRepo, "README.md"), "feature\n");
    assert.equal((await spawnAsync("git", ["add", "README.md"], { cwd: outerRepo, env: gitEnv })).status, 0);
    assert.equal((await spawnAsync("git", ["commit", "-q", "-m", "outer-feature"], { cwd: outerRepo, env: gitEnv })).status, 0);

    const closeout = resolveT3CloseoutBaseline(outerRepo, { baseRef: "upstream-main", env: gitEnv });
    assert.equal(closeout.status, "resolved", `expected resolved via merge-base ${outerMbSha}: ${closeout.reason}`);
    assert.equal(closeout.sha, t3MbSha, "closeout baseline must resolve outer merge-base gitlink, not diverged baseRef");

    const preflight = buildT3codePreflightCheckForTest(outerRepo, "upstream-main", gitEnv);
    assert.match(preflight.command, new RegExp(`--base ${t3MbSha}`));
    const preflightRes = preflight.runner(outerRepo, { env: gitEnv });
    assert.equal(preflightRes.status, "NOT RUN", `expected clean NOT RUN (not BLOCKED on unfetched baseRef gitlink): ${preflightRes.reason}`);

    // Unrelated history (no merge-base) must report unavailable with null sha rather than diverged baseRef gitlink.
    assert.equal((await spawnAsync("git", ["checkout", "-q", "--orphan", "unrelated"], { cwd: outerRepo, env: gitEnv })).status, 0);
    writeFileSync(join(outerRepo, "orphan.txt"), "x\n");
    assert.equal((await spawnAsync("git", ["add", "orphan.txt"], { cwd: outerRepo, env: gitEnv })).status, 0);
    assert.equal((await spawnAsync("git", ["commit", "-q", "-m", "orphan"], { cwd: outerRepo, env: gitEnv })).status, 0);
    const unrelatedCloseout = resolveT3CloseoutBaseline(outerRepo, { baseRef: "upstream-main", env: gitEnv });
    assert.equal(unrelatedCloseout.status, "unavailable");
    assert.equal(unrelatedCloseout.sha, null);
    const unrelatedPlan = buildT3codePreflightCheckForTest(outerRepo, "upstream-main", gitEnv);
    assert.equal(Boolean(unrelatedPlan.preBlockedReason), true);
    assert.equal(unrelatedPlan.command.includes(t3NewSha), false);
  } finally {
    rmSync(work, { recursive: true, force: true });
  }
});

function buildT3codePreflightCheckForTest(outerRepo, baseRef, env) {
  const check = buildPreflightPlan(outerRepo, ["t3code"], { baseRef, env }).find((c) => c.id === "t3code-preflight");
  assert.ok(check);
  return check;
}

test("buildPreflightPlan forwards caller env to git-migrations-immutable, doc-links-and-headers, and openapi-and-sdk-go-compat", async () => {
  const work = mkdtempSync(join(tmpdir(), "og-preflight-env-"));
  try {
    const fakeBin = join(work, "bin");
    const repo = join(work, "repo");
    const gitLog = join(work, "git.log");
    const docLog = join(work, "doc.log");
    mkdirSync(fakeBin, { recursive: true });
    mkdirSync(join(repo, "scripts"), { recursive: true });
    const realGit = (await spawnAsync("which", ["git"], { encoding: "utf8" })).stdout.trim();
    assert.ok(realGit);
    writeFileSync(
      join(fakeBin, "git"),
      `#!/usr/bin/env bash
printf '%s\\n' "\${OG_ENV_SENTINEL:-unset} $*" >> "${gitLog}"
if [ "\${1:-}" = "tag" ]; then
  printf 'v9.8.7\\n'
  exit 0
fi
if [ "\${1:-}" = "rev-parse" ] || [ "\${1:-}" = "diff" ]; then
  exit 0
fi
exec "${realGit}" "$@"
`,
      { mode: 0o755 },
    );
    writeFileSync(
      join(repo, "scripts/check-doc-links.mjs"),
      `import { writeFileSync } from "node:fs";
writeFileSync(${JSON.stringify(docLog)}, process.env.OG_ENV_SENTINEL ?? "unset");
`,
    );

    const customEnv = {
      ...process.env,
      PATH: `${fakeBin}:${process.env.PATH || ""}`,
      OG_ENV_SENTINEL: "custom-caller-env",
    };
    const plan = buildPreflightPlan(repo, ["docs/a.md", "server/api/openapi.yaml"], {
      baseRef: "origin/main",
      env: customEnv,
    });
    const mig = plan.find((c) => c.id === "git-migrations-immutable");
    const docs = plan.find((c) => c.id === "doc-links-and-headers");
    const openapi = plan.find((c) => c.id === "openapi-and-sdk-go-compat");
    assert.ok(mig && docs && openapi);
    assert.match(openapi.command, /API_BASE=v9\.8\.7/);
    assert.equal(mig.runner(repo, { env: customEnv }).status, "PASS");
    assert.equal(docs.runner(repo, { env: customEnv }).status, "PASS");

    const gitLogged = readFileSyncSafe(gitLog);
    assert.match(gitLogged, /^custom-caller-env tag --list v\* --sort=-v:refname$/m);
    assert.match(gitLogged, /^custom-caller-env rev-parse --verify --quiet origin\/main\^\{commit\}$/m);
    assert.match(gitLogged, /^custom-caller-env diff --no-renames --name-status -z origin\/main -- server\/internal\/store\/migrations$/m);
    assert.equal(readFileSyncSafe(docLog), "custom-caller-env");
  } finally {
    rmSync(work, { recursive: true, force: true });
  }
});

test("runFastChecks executes independent Go guard checks concurrently while preserving deterministic order, failure details, and BLOCKED semantics", async () => {
  const work = mkdtempSync(join(tmpdir(), "og-fast-parallel-"));
  try {
    const repo = join(work, "repo");
    const fakeBin = join(work, "bin");
    const barrierDir = join(work, "barrier");
    mkdirSync(join(repo, "scripts"), { recursive: true });
    mkdirSync(join(repo, "server/cmd/app"), { recursive: true });
    mkdirSync(join(repo, "server/internal/pkg"), { recursive: true });
    mkdirSync(join(repo, ".agents/skills/demo"), { recursive: true });
    mkdirSync(join(repo, ".claude/skills"), { recursive: true });
    mkdirSync(fakeBin, { recursive: true });
    mkdirSync(barrierDir, { recursive: true });

    symlinkSync("../../.agents/skills/demo", join(repo, ".claude/skills/demo"));
    writeFileSync(join(repo, "server/go.mod"), "module github.com/opengent7/opengent/server\n\ngo 1.24\n");
    writeFileSync(join(repo, "server/internal/pkg/pkg.go"), "package pkg\nfunc Ping() {}\n");
    writeFileSync(
      join(repo, "server/cmd/app/main.go"),
      'package main\nimport "github.com/opengent7/opengent/server/internal/pkg"\nfunc main() { pkg.Ping() }\n',
    );
    writeFileSync(join(repo, "scripts/check-doc-links.mjs"), "process.exit(0);\n");

    const expectedOrder = [
      "toolchain-visibility",
      "doc-links-and-headers",
      "skill-symlink-parity",
      "go-cmd-wiring-parity",
      "go-core-guards",
      "go-migrations-guards",
      "go-gateway-cred-parity",
      "git-migrations-immutable",
      "api-compat-readiness",
    ];

    // Fake `go` waits at a 3-process rendezvous barrier to prove concurrent execution,
    // then finishes out-of-order (migrations -> gateway -> core) and supports targeted failure injection.
    writeFileSync(
      join(fakeBin, "go"),
      `#!/usr/bin/env bash
set -euo pipefail
kind="core"
for arg in "$@"; do
  if [ "$arg" = "./internal/store" ]; then kind="migrations"; fi
  if [ "$arg" = "./internal/gateway" ]; then kind="gateway"; fi
done
if [ -n "\${OG_FAST_BARRIER_DIR:-}" ]; then
  : > "\${OG_FAST_BARRIER_DIR}/\${kind}.started"
  deadline=$(( $(date +%s) + 3 ))
  while [ "$(ls -1 "\${OG_FAST_BARRIER_DIR}"/*.started 2>/dev/null | wc -l | tr -d ' ')" -lt 3 ]; do
    if [ "$(date +%s)" -ge "$deadline" ]; then
      echo "barrier timeout waiting for concurrent go guards" >&2
      exit 99
    fi
    sleep 0.02
  done
  if [ "$kind" = "core" ]; then sleep 0.08; elif [ "$kind" = "gateway" ]; then sleep 0.04; fi
fi
if [ "\${OG_FAST_FAIL_KIND:-}" = "$kind" ]; then
  echo "injected failure for \${kind}" >&2
  exit 1
fi
exit 0
`,
      { mode: 0o755 },
    );

    // 1) Concurrent PASS: all 3 Go guards hit the rendezvous barrier simultaneously and exit out-of-order,
    // yet checks[] keeps exact deterministic order.
    const passEnv = {
      ...cleanBaseEnv,
      PATH: `${fakeBin}:${cleanBaseEnv.PATH || ""}`,
      OG_FAST_BARRIER_DIR: barrierDir,
    };
    const passRes = await runFastChecks(repo, { env: passEnv });
    assert.deepEqual(
      passRes.checks.map((c) => c.id),
      expectedOrder,
    );
    for (const id of ["doc-links-and-headers", "skill-symlink-parity", "go-cmd-wiring-parity", "go-core-guards", "go-migrations-guards", "go-gateway-cred-parity"]) {
      const item = passRes.checks.find((c) => c.id === id);
      assert.equal(item.status, "PASS", `expected ${id} PASS, got ${item.status}: ${item.reason}`);
    }

    // 2) Targeted FAIL via CLI `--mode fast --json`: exact order, FAIL reason, and exit code 1.
    const failEnv = {
      ...cleanBaseEnv,
      PATH: `${fakeBin}:${cleanBaseEnv.PATH || ""}`,
      OG_FAST_FAIL_KIND: "migrations",
    };
    const cliFail = await spawnAsync(
      process.execPath,
      ["scripts/harness-audit.mjs", "--mode", "fast", "--root", repo, "--json"],
      { cwd: repoRoot, env: failEnv, encoding: "utf8" },
    );
    assert.equal(cliFail.status, EXIT_FAIL);
    const parsedFail = JSON.parse(cliFail.stdout);
    assert.equal(parsedFail.mode, "fast");
    assert.equal(parsedFail.status, "FAIL");
    assert.equal(parsedFail.exitCode, EXIT_FAIL);
    assert.deepEqual(
      parsedFail.checks.map((c) => c.id),
      expectedOrder,
    );
    assert.equal(parsedFail.checks.find((c) => c.id === "go-core-guards").status, "PASS");
    const migFail = parsedFail.checks.find((c) => c.id === "go-migrations-guards");
    assert.equal(migFail.status, "FAIL");
    assert.match(migFail.reason, /injected failure for migrations/);
    assert.equal(parsedFail.checks.find((c) => c.id === "go-gateway-cred-parity").status, "PASS");

    // 3) Missing `go` in PATH -> BLOCKED (exit 2) for all 3 Go checks in exact order.
    const noGoEnv = { ...cleanBaseEnv, PATH: "" };
    const cliBlocked = await spawnAsync(
      process.execPath,
      ["scripts/harness-audit.mjs", "--mode", "fast", "--root", repo, "--json"],
      { cwd: repoRoot, env: noGoEnv, encoding: "utf8" },
    );
    assert.equal(cliBlocked.status, EXIT_BLOCKED);
    const parsedBlocked = JSON.parse(cliBlocked.stdout);
    assert.equal(parsedBlocked.status, "BLOCKED");
    assert.equal(parsedBlocked.exitCode, EXIT_BLOCKED);
    assert.deepEqual(
      parsedBlocked.checks.map((c) => c.id),
      expectedOrder,
    );
    for (const id of ["go-core-guards", "go-migrations-guards", "go-gateway-cred-parity"]) {
      assert.equal(parsedBlocked.checks.find((c) => c.id === id).status, "BLOCKED");
    }
  } finally {
    rmSync(work, { recursive: true, force: true });
  }
});

test("createConcurrencyLimiter and runPreflightAsync reject invalid concurrency values", async () => {
  const invalidValues = [
    NaN,
    "bad",
    "2",
    0,
    -1,
    1.5,
    Infinity,
    -Infinity,
    null,
    Number.MAX_SAFE_INTEGER + 1,
  ];
  for (const bad of invalidValues) {
    assert.throws(
      () => createConcurrencyLimiter(bad),
      RangeError,
      `expected createConcurrencyLimiter(${String(bad)}) to throw RangeError`,
    );
    await assert.rejects(
      () => runPreflightAsync(repoRoot, { dryRun: true, concurrency: bad }),
      RangeError,
      `expected runPreflightAsync(..., { concurrency: ${String(bad)} }) to reject with RangeError`,
    );
  }
});

test("runCmdAsync enforces combined stdout+stderr maxBuffer and waits for child exit before resolving", async () => {
  const work = mkdtempSync(join(tmpdir(), "og-runcmd-async-"));
  try {
    // 1) Exact boundary: stdout (60B) + stderr (40B) === maxBuffer (100B) must PASS.
    const exactRes = await runCmdAsync(
      process.execPath,
      [
        "-e",
        'process.stdout.write("a".repeat(60)); process.stderr.write("b".repeat(40));',
      ],
      { cwd: work, maxBuffer: 100 },
    );
    assert.equal(exactRes.ok, true);
    assert.equal(exactRes.stdout, "a".repeat(60));
    assert.equal(exactRes.stderr, "b".repeat(40));

    // Exact 0-byte boundary with maxBuffer: 0 must PASS.
    const zeroRes = await runCmdAsync(process.execPath, ["-e", "process.exit(0);"], {
      cwd: work,
      maxBuffer: 0,
    });
    assert.equal(zeroRes.ok, true);

    // 2) Single-stream overflow (stdout > maxBuffer).
    const singleOverflow = await runCmdAsync(
      process.execPath,
      ["-e", 'process.stdout.write("x".repeat(150));'],
      { cwd: work, maxBuffer: 100 },
    );
    assert.equal(singleOverflow.ok, false);
    assert.match(singleOverflow.stderr, /maxBuffer \(100 bytes\) exceeded/);
    assert.ok(Buffer.byteLength(singleOverflow.stdout, "utf8") <= 100);

    // 3) Combined stdout + stderr overflow (60B + 60B = 120B > 100B, each stream < 100B individually).
    const combinedOverflow = await runCmdAsync(
      process.execPath,
      [
        "-e",
        'process.stdout.write("a".repeat(60)); process.stderr.write("b".repeat(60));',
      ],
      { cwd: work, maxBuffer: 100 },
    );
    assert.equal(combinedOverflow.ok, false);
    assert.match(combinedOverflow.stderr, /maxBuffer \(100 bytes\) exceeded/);
    const capturedStderrOnly = combinedOverflow.stderr.replace(/\n?maxBuffer \(100 bytes\) exceeded$/, "");
    assert.ok(
      Buffer.byteLength(combinedOverflow.stdout, "utf8") + Buffer.byteLength(capturedStderrOnly, "utf8") <= 100,
    );

    // 4) SIGTERM-trapping child overflows maxBuffer and stays alive ~150ms before exiting:
    // under concurrency=1, child 2 MUST NOT start until child 1 has exited.
    const eventsFile = join(work, "trap-events.log");
    const trapChild = join(work, "trap-child.mjs");
    writeFileSync(
      trapChild,
      `import { appendFileSync } from "node:fs";
const eventsFile = process.argv[2];
process.on("SIGTERM", () => {
  setTimeout(() => {
    appendFileSync(eventsFile, "child1-exiting\\n");
    process.exit(0);
  }, 150);
});
appendFileSync(eventsFile, "child1-started\\n");
process.stdout.write("z".repeat(400));
setTimeout(() => {
  appendFileSync(eventsFile, "child1-timeout\\n");
  process.exit(0);
}, 3000);
`,
    );
    const secondChild = join(work, "second-child.mjs");
    writeFileSync(
      secondChild,
      `import { appendFileSync } from "node:fs";
appendFileSync(process.argv[2], "child2-started\\n");
`,
    );

    const trapLimit = createConcurrencyLimiter(1);
    const trapSeqResults = await Promise.all(
      ["first", "second"].map((which) =>
        trapLimit(async () => {
          if (which === "first") {
            return runCmdAsync(process.execPath, [trapChild, eventsFile], {
              cwd: work,
              maxBuffer: 64,
              killGraceMs: 1000,
            });
          }
          return runCmdAsync(process.execPath, [secondChild, eventsFile], { cwd: work });
        }),
      ),
    );
    assert.equal(trapSeqResults[0].ok, false);
    assert.equal(trapSeqResults[0].status, null);
    assert.match(trapSeqResults[0].stderr, /maxBuffer \(64 bytes\) exceeded/);
    assert.equal(trapSeqResults[1].ok, true);
    const trapEvents = readFileSyncSafe(eventsFile).trim().split("\n");
    assert.deepEqual(trapEvents, ["child1-started", "child1-exiting", "child2-started"]);

    // 4b) Overflowed child trapping SIGTERM and exiting with 0, 2, or 3 MUST always report status: null
    // (matching spawnSync ENOBUFS semantics so callers like formatT3Result never misclassify 2->BLOCKED or 3->NOT RUN).
    const exitCodeTrapChild = join(work, "exit-code-trap-child.mjs");
    writeFileSync(
      exitCodeTrapChild,
      `const code = Number(process.argv[2]);
process.on("SIGTERM", () => process.exit(code));
process.stdout.write("w".repeat(400));
setTimeout(() => process.exit(code), 3000);
`,
    );
    for (const trapExitCode of [0, 2, 3]) {
      const overflowRes = await runCmdAsync(
        process.execPath,
        [exitCodeTrapChild, String(trapExitCode)],
        { cwd: work, maxBuffer: 64, killGraceMs: 1000 },
      );
      assert.equal(overflowRes.ok, false, `expected ok=false when overflowed child exits ${trapExitCode}`);
      assert.equal(
        overflowRes.status,
        null,
        `expected status=null when overflowed child traps SIGTERM and exits ${trapExitCode}`,
      );
      assert.match(overflowRes.stderr, /maxBuffer \(64 bytes\) exceeded/);
    }

    // 5) Child that completely ignores SIGTERM is force-killed via SIGKILL escalation,
    // and is confirmed dead (ESRCH) before child 2 starts under concurrency=1.
    const pidFile = join(work, "stubborn.pid");
    const stubbornChild = join(work, "stubborn-child.mjs");
    writeFileSync(
      stubbornChild,
      `import { writeFileSync } from "node:fs";
process.on("SIGTERM", () => {
  // Intentionally ignore SIGTERM to verify SIGKILL escalation.
});
writeFileSync(process.argv[2], String(process.pid));
process.stdout.write("q".repeat(400));
setInterval(() => {}, 1000);
`,
    );
    let child1DeadWhenChild2Ran = false;
    const killLimit = createConcurrencyLimiter(1);
    const killSeqResults = await Promise.all(
      ["stubborn", "after"].map((which) =>
        killLimit(async () => {
          if (which === "stubborn") {
            return runCmdAsync(process.execPath, [stubbornChild, pidFile], {
              cwd: work,
              maxBuffer: 64,
              killGraceMs: 120,
            });
          }
          const pid = Number(readFileSyncSafe(pidFile).trim());
          assert.ok(Number.isInteger(pid) && pid > 0);
          try {
            process.kill(pid, 0);
            child1DeadWhenChild2Ran = false;
          } catch (err) {
            child1DeadWhenChild2Ran = err?.code === "ESRCH";
          }
          return runCmdAsync(process.execPath, ["-e", "process.exit(0);"], { cwd: work });
        }),
      ),
    );
    assert.equal(killSeqResults[0].ok, false);
    assert.match(killSeqResults[0].stderr, /maxBuffer \(64 bytes\) exceeded/);
    assert.equal(killSeqResults[1].ok, true);
    assert.equal(child1DeadWhenChild2Ran, true, "stubborn child must be dead before next sequential worker starts");
  } finally {
    rmSync(work, { recursive: true, force: true });
  }
});

test("runPreflightAsync proves bounded parallelism (concurrency 1, 2, default 3), bounded golangci-lint concurrency, and deterministic order", async () => {
  const work = mkdtempSync(join(tmpdir(), "og-preflight-async-"));
  try {
    const repo = join(work, "repo");
    const fakeBin = join(work, "bin");
    const goArgsLog = join(work, "go-args.log");
    mkdirSync(join(repo, "docs"), { recursive: true });
    mkdirSync(join(repo, "scripts"), { recursive: true });
    mkdirSync(join(repo, "server/cmd/app"), { recursive: true });
    mkdirSync(join(repo, "server/internal/pkg"), { recursive: true });
    mkdirSync(fakeBin, { recursive: true });

    const runGit = async (args) => {
      const r = await spawnAsync("git", args, { cwd: repo, env: cleanBaseEnv, encoding: "utf8" });
      assert.equal(r.status, 0, `git ${args.join(" ")} failed: ${r.stderr}`);
    };
    await runGit(["init", "-q", "-b", "main"]);
    await runGit(["config", "user.email", "t@og.local"]);
    await runGit(["config", "user.name", "Test"]);

    // Shared tracker helper invoked by all async preflight subprocesses (doc-links, go checks, script tests)
    // to synchronize on a rendezvous barrier and record peak simultaneous active workers.
    writeFileSync(
      join(repo, "scripts/track-concurrency.mjs"),
      `import { appendFileSync, readdirSync, rmSync, writeFileSync } from "node:fs";
import { join } from "node:path";

export async function trackSlot(label) {
  const dir = process.env.OG_TRACK_DIR;
  if (!dir) return;
  const barrierTarget = Number(process.env.OG_BARRIER_TARGET || "1");
  const token = \`\${label}-\${process.pid}-\${Math.random().toString(36).slice(2, 8)}\`;
  const activeFile = join(dir, \`active.\${token}\`);
  const startedFile = join(dir, \`started.\${label}\`);
  writeFileSync(activeFile, String(process.pid));
  try {
    writeFileSync(startedFile, String(process.pid));
    const sample = () => {
      const count = readdirSync(dir).filter((f) => f.startsWith("active.")).length;
      appendFileSync(join(dir, "samples.log"), \`\${count}\\n\`);
    };
    sample();
    const deadline = Date.now() + 3000;
    while (readdirSync(dir).filter((f) => f.startsWith("started.")).length < barrierTarget) {
      sample();
      if (Date.now() > deadline) {
        throw new Error(\`barrier timeout waiting for \${barrierTarget} concurrent preflight checks\`);
      }
      await new Promise((r) => setTimeout(r, 15));
    }
    sample();
    await new Promise((r) => setTimeout(r, 60));
    sample();
  } finally {
    rmSync(activeFile, { force: true });
  }
}
`,
    );

    writeFileSync(join(repo, "Makefile"), "all:\n\t@true\n");
    writeFileSync(join(repo, "server/go.mod"), "module github.com/opengent7/opengent/server\n\ngo 1.24\n");
    writeFileSync(join(repo, "server/internal/pkg/pkg.go"), "package pkg\nfunc Ping() {}\n");
    writeFileSync(
      join(repo, "server/cmd/app/main.go"),
      'package main\nimport "github.com/opengent7/opengent/server/internal/pkg"\nfunc main() { pkg.Ping() }\n',
    );
    writeFileSync(join(repo, "docs/guide.md"), "# Guide\n");
    writeFileSync(
      join(repo, "scripts/check-doc-links.mjs"),
      'import { trackSlot } from "./track-concurrency.mjs"; await trackSlot("doc-links");\n',
    );
    writeFileSync(join(repo, "scripts/demo.mjs"), "export const ok = true;\n");
    writeFileSync(
      join(repo, "scripts/demo.test.mjs"),
      'import { describe, test } from "node:test"; import assert from "node:assert/strict"; import { trackSlot } from "./track-concurrency.mjs"; test("ok", async () => { await trackSlot("scripts-test"); assert.equal(1, 1); });\n',
    );
    await runGit(["add", "."]);
    await runGit(["commit", "-q", "-m", "init"]);

    // Modify docs, Makefile, scripts, and Go package so 6 independent async subprocess checks are planned:
    // doc-links-and-headers, doccontract-go-tests, factory-spec-check, go-changed-packages, scripts-node-tests, repo-root-guards.
    writeFileSync(join(repo, "docs/guide.md"), "# Guide updated\n");
    writeFileSync(join(repo, "Makefile"), "all:\n\t@echo ok\n");
    writeFileSync(join(repo, "scripts/demo.mjs"), "export const ok = 2;\n");
    writeFileSync(join(repo, "server/internal/pkg/pkg.go"), "package pkg\nfunc Ping() { _ = 1 }\n");

    writeFileSync(
      join(fakeBin, "go"),
      `#!/usr/bin/env bash
set -euo pipefail
printf '%s\\n' "$*" >> "${goArgsLog}"
label="go-other"
case "$*" in
  *internal/doccontract*) label="doccontract" ;;
  *factoryctl*) label="factory" ;;
  *golangci-lint*) label="go-changed-lint" ;;
  *"test -short ./internal/pkg"*) label="go-changed-test" ;;
  *"test -short ."*) label="repo-root" ;;
esac
if [ -n "\${OG_TRACK_DIR:-}" ]; then
  "${process.execPath}" --input-type=module -e 'import { trackSlot } from ${JSON.stringify(join(repo, "scripts/track-concurrency.mjs"))}; await trackSlot(process.argv[1]);' "$label"
fi
if [ "\${OG_FAIL_GO_TEST:-}" = "1" ] && [ "\${1:-}" = "test" ] && [ "\${3:-}" = "./internal/pkg" ]; then
  echo "injected go test failure" >&2
  exit 1
fi
exit 0
`,
      { mode: 0o755 },
    );

    const baseEnv = { ...cleanBaseEnv, PATH: `${fakeBin}:${cleanBaseEnv.PATH || ""}` };
    const syncPlan = buildPreflightPlan(
      repo,
      ["Makefile", "docs/guide.md", "scripts/demo.mjs", "server/internal/pkg/pkg.go"],
      { env: baseEnv },
    );
    assert.ok(syncPlan.length >= 6, `expected >= 6 planned checks, got ${syncPlan.length}`);

    for (const [caseName, concurrencyOpt, expectedPeak] of [
      ["concurrency=1", 1, 1],
      ["concurrency=2", 2, 2],
      [`default(${DEFAULT_PREFLIGHT_CONCURRENCY})`, undefined, DEFAULT_PREFLIGHT_CONCURRENCY],
    ]) {
      const trackDir = join(work, `track-${expectedPeak}`);
      mkdirSync(trackDir, { recursive: true });
      const runEnv = {
        ...baseEnv,
        OG_TRACK_DIR: trackDir,
        OG_BARRIER_TARGET: String(expectedPeak),
      };
      const res =
        concurrencyOpt === undefined
          ? await runPreflightAsync(repo, { env: runEnv })
          : await runPreflightAsync(repo, { env: runEnv, concurrency: concurrencyOpt });
      assert.equal(res.status, "PASS", `${caseName}: expected PASS, got ${res.status}`);
      assert.equal(res.exitCode, EXIT_PASS);
      assert.deepEqual(
        res.checks.map((c) => c.id),
        syncPlan.map((c) => c.id),
      );
      const samples = readFileSyncSafe(join(trackDir, "samples.log"))
        .trim()
        .split("\n")
        .filter(Boolean)
        .map(Number);
      const peakActive = Math.max(...samples);
      assert.equal(
        peakActive,
        expectedPeak,
        `${caseName}: expected peak simultaneous active workers=${expectedPeak}, got ${peakActive} (samples=${samples.join(",")})`,
      );
    }

    const goLog = readFileSyncSafe(goArgsLog);
    assert.match(goLog, /^tool golangci-lint run --concurrency=[1-4] \.\/internal\/pkg$/m);

    // Failure in one check must propagate FAIL while keeping deterministic check order.
    const asyncFail = await runPreflightAsync(repo, { env: { ...baseEnv, OG_FAIL_GO_TEST: "1" } });
    assert.equal(asyncFail.status, "FAIL");
    assert.equal(asyncFail.exitCode, EXIT_FAIL);
    assert.deepEqual(
      asyncFail.checks.map((c) => c.id),
      syncPlan.map((c) => c.id),
    );
    assert.equal(asyncFail.checks.find((c) => c.id === "doc-links-and-headers").status, "PASS");
    const goCheck = asyncFail.checks.find((c) => c.id === "go-changed-packages");
    assert.equal(goCheck.status, "FAIL");
    assert.match(goCheck.reason, /injected go test failure/);
  } finally {
    rmSync(work, { recursive: true, force: true });
  }
});

test("runPreflightAsync parallelizes intra-check subcommands within concurrency cap while serializing golangci-lint and preserving first-failure order", async () => {
  const work = mkdtempSync(join(tmpdir(), "og-preflight-intracheck-"));
  const repo = join(work, "repo");
  const fakeBin = join(work, "bin");
  mkdirSync(join(repo, "server/internal/pkg"), { recursive: true });
  mkdirSync(join(repo, "server/test"), { recursive: true });
  mkdirSync(join(repo, "scripts"), { recursive: true });
  mkdirSync(fakeBin, { recursive: true });

  const gitEnv = {
    ...cleanBaseEnv,
    GIT_AUTHOR_NAME: "test",
    GIT_AUTHOR_EMAIL: "test@example.com",
    GIT_COMMITTER_NAME: "test",
    GIT_COMMITTER_EMAIL: "test@example.com",
  };
  const runGit = async (args) => {
    const res = await spawnAsync("git", args, { cwd: repo, env: gitEnv });
    assert.equal(res.status, 0, `git ${args.join(" ")} failed: ${res.stderr}`);
  };

  try {
    await runGit(["init", "-q"]);
    writeFileSync(join(repo, "server/go.mod"), "module example.com/test\n\ngo 1.26\n");
    writeFileSync(join(repo, "server/internal/pkg/pkg.go"), "package pkg\nfunc Ping() {}\n");
    writeFileSync(join(repo, "server/test/int_test.go"), "//go:build integration\npackage test\n");
    await runGit(["add", "."]);
    await runGit(["commit", "-q", "-m", "init"]);

    // Modify server unit + server/test so go-changed-packages plans 4 subcommands:
    // unit golangci-lint, unit go test -short, integration golangci-lint, integration go test -c.
    writeFileSync(join(repo, "server/internal/pkg/pkg.go"), "package pkg\nfunc Ping() { _ = 1 }\n");
    writeFileSync(join(repo, "server/test/int_test.go"), "//go:build integration\npackage test\nvar _ = 1\n");

    const lintOverlapFile = join(work, "lint-overlap.txt");
    const peakFile = join(work, "peak.txt");
    const executedCmdsFile = join(work, "executed.txt");
    const activeLockDir = join(work, "active");
    const lintLockDir = join(work, "lint-active");
    mkdirSync(activeLockDir, { recursive: true });
    mkdirSync(lintLockDir, { recursive: true });

    writeFileSync(
      join(fakeBin, "go"),
      `#!/usr/bin/env bash
set -euo pipefail
"${process.execPath}" --input-type=module -e '
import { appendFileSync, readdirSync, rmSync, writeFileSync } from "node:fs";
import { join } from "node:path";
const args = process.argv.slice(1);
const isLint = args[0] === "tool" && args[1] === "golangci-lint";
const isUnitLint = isLint && !args.includes("--build-tags=integration");
const isIntLint = isLint && args.includes("--build-tags=integration");
const isUnitTest = args[0] === "test" && args[1] === "-short";
const isIntCompile = args[0] === "test" && args[1] === "-tags=integration";
const cmdId = isUnitLint ? "unit-lint" : isIntLint ? "int-lint" : isUnitTest ? "unit-test" : isIntCompile ? "int-compile" : "other";
const id = process.pid + "-" + Math.random().toString(36).slice(2);
const activeDir = ${JSON.stringify(activeLockDir)};
const lintDir = ${JSON.stringify(lintLockDir)};
writeFileSync(join(activeDir, id), "1");
if (isLint) writeFileSync(join(lintDir, id), "1");
try {
  appendFileSync(${JSON.stringify(executedCmdsFile)}, cmdId + "\\n");
  const activeCount = readdirSync(activeDir).length;
  appendFileSync(${JSON.stringify(peakFile)}, String(activeCount) + "\\n");
  if (isLint) {
    const lintCount = readdirSync(lintDir).length;
    if (lintCount > 1) appendFileSync(${JSON.stringify(lintOverlapFile)}, "OVERLAP:" + lintCount + "\\n");
  }
  const failMode = process.env.OG_FAIL_ORDER_TEST === "1";
  const delayMs = failMode ? (isUnitLint ? 180 : 20) : 120;
  await new Promise((r) => setTimeout(r, delayMs));
  if (failMode && isUnitLint) { console.error("first-command-lint-error"); process.exitCode = 1; }
  if (failMode && isUnitTest) { console.error("second-command-fast-test-error"); process.exitCode = 1; }
} finally {
  rmSync(join(activeDir, id), { force: true });
  if (isLint) rmSync(join(lintDir, id), { force: true });
}
' "$@"
`,
      { mode: 0o755 },
    );

    const baseEnv = { ...cleanBaseEnv, PATH: `${fakeBin}:${cleanBaseEnv.PATH || ""}` };
    const plan = buildPreflightPlan(repo, ["server/internal/pkg/pkg.go", "server/test/int_test.go"], { env: baseEnv });
    const goCheck = plan.find((c) => c.id === "go-changed-packages");
    assert.ok(goCheck);

    // Run only go-changed-packages via runPreflightAsync (concurrency=3):
    // golangci-lint runs serialized with itself (overlap=0), while overlapping with go test -short & integration compile (peak >= 2, <= 3).
    const res = await runPreflightAsync(repo, { env: baseEnv, concurrency: 3 });
    assert.equal(res.status, "PASS", `expected PASS, got ${JSON.stringify(res.checks)}`);
    assert.equal(existsSync(lintOverlapFile), false, "unit and integration golangci-lint must not overlap");
    const executed = readFileSyncSafe(executedCmdsFile).trim().split("\n").filter(Boolean).sort();
    assert.deepEqual(executed, ["int-compile", "int-lint", "unit-lint", "unit-test"], "all 4 planned Go subcommands must execute once");
    const samples = readFileSyncSafe(peakFile).trim().split("\n").filter(Boolean).map(Number);
    const peak = Math.max(...samples);
    assert.ok(peak >= 2 && peak <= 3, `expected intra-check peak in [2,3], got ${peak} (samples=${samples.join(",")})`);

    // Deterministic first-failure ordering: even though unit test fails in 20ms and unit lint fails in 180ms,
    // reason must report the earlier command (golangci-lint) deterministically.
    const failRes = await runPreflightAsync(repo, { env: { ...baseEnv, OG_FAIL_ORDER_TEST: "1" }, concurrency: 3 });
    assert.equal(failRes.status, "FAIL");
    const failedGo = failRes.checks.find((c) => c.id === "go-changed-packages");
    assert.equal(failedGo.status, "FAIL");
    assert.match(failedGo.reason, /first-command-lint-error/);
  } finally {
    rmSync(work, { recursive: true, force: true });
  }
});

test("createConcurrencyLimiter enforces atomic FIFO permit handoff under microtask interleaving and rejections, and t3code preparation respects concurrency=1", async () => {
  // 1. Atomic FIFO permit transfer under microtask interleaving + worker rejection.
  const limit1 = createConcurrencyLimiter(1);
  let active = 0;
  let peak = 0;
  const order = [];
  let releaseA;
  const aGate = new Promise((r) => {
    releaseA = r;
  });

  const pA = limit1(async () => {
    active += 1;
    peak = Math.max(peak, active);
    order.push("A-start");
    await aGate;
    order.push("A-end");
    active -= 1;
    return "A";
  });
  const pB = limit1(async () => {
    active += 1;
    peak = Math.max(peak, active);
    order.push("B-start");
    await Promise.resolve();
    order.push("B-end");
    active -= 1;
    throw new Error("boom-B");
  });
  // Release A and yield two microtasks so A's finally hands off the permit to queued B
  // before C arrives; an implementation that decrements active before resuming B allows C to jump the queue.
  releaseA();
  await Promise.resolve();
  await Promise.resolve();
  const pC = limit1(async () => {
    active += 1;
    peak = Math.max(peak, active);
    order.push("C-start");
    await Promise.resolve();
    active -= 1;
    return "C";
  });

  assert.equal(await pA, "A");
  await assert.rejects(pB, /boom-B/);
  assert.equal(await pC, "C");
  assert.equal(peak, 1, `limiter(1) must never exceed peak 1, got ${peak}`);
  assert.deepEqual(order, ["A-start", "A-end", "B-start", "B-end", "C-start"]);

  // 2. Mixed docs + t3code gitlink plan at concurrency=1 must not run t3code prepareT3Run while docs check holds the permit.
  const work = mkdtempSync(join(tmpdir(), "og-preflight-t3-serial-"));
  try {
    const repo = join(work, "repo");
    const t3Dir = join(repo, "t3code");
    const eventsLog = join(work, "events.log");
    const fakeBin = join(work, "bin");
    mkdirSync(join(repo, "docs"), { recursive: true });
    mkdirSync(join(repo, "scripts"), { recursive: true });
    mkdirSync(t3Dir, { recursive: true });
    mkdirSync(fakeBin, { recursive: true });

    const gitEnv = {
      ...cleanBaseEnv,
      GIT_AUTHOR_NAME: "test",
      GIT_AUTHOR_EMAIL: "test@example.com",
      GIT_COMMITTER_NAME: "test",
      GIT_COMMITTER_EMAIL: "test@example.com",
    };
    const runGit = async (cwd, args) => {
      const r = await spawnAsync("git", args, { cwd, env: gitEnv });
      assert.equal(r.status, 0, r.stderr);
      return r.stdout.trim();
    };
    await runGit(t3Dir, ["init", "-q", "-b", "main"]);
    writeFileSync(join(t3Dir, "a.ts"), "export const a = 1;\n");
    await runGit(t3Dir, ["add", "."]);
    await runGit(t3Dir, ["commit", "-q", "-m", "t3-init"]);
    const t3Sha1 = await runGit(t3Dir, ["rev-parse", "HEAD"]);

    await runGit(repo, ["init", "-q", "-b", "main"]);
    writeFileSync(join(repo, "docs/guide.md"), "# Guide\n");
    writeFileSync(
      join(repo, "scripts/check-doc-links.mjs"),
      `import { appendFileSync } from "node:fs";
appendFileSync(${JSON.stringify(eventsLog)}, "doc-start\\n");
await new Promise((r) => setTimeout(r, 150));
appendFileSync(${JSON.stringify(eventsLog)}, "doc-end\\n");
`,
    );
    writeFileSync(
      join(repo, "scripts/t3code-fast-check.sh"),
      `#!/usr/bin/env bash
echo "t3-fast-check" >> ${JSON.stringify(eventsLog)}
exit 3
`,
      { mode: 0o755 },
    );
    await runGit(repo, ["add", "docs/guide.md", "scripts/check-doc-links.mjs", "scripts/t3code-fast-check.sh"]);
    await runGit(repo, ["update-index", "--add", "--cacheinfo", `160000,${t3Sha1},t3code`]);
    await runGit(repo, ["commit", "-q", "-m", "init"]);
    const baseSha = await runGit(repo, ["rev-parse", "HEAD"]);

    writeFileSync(join(repo, "docs/guide.md"), "# Guide 2\n");
    writeFileSync(join(t3Dir, "a.ts"), "export const a = 2;\n");
    await runGit(t3Dir, ["add", "."]);
    await runGit(t3Dir, ["commit", "-q", "-m", "t3-next"]);
    const t3Sha2 = await runGit(t3Dir, ["rev-parse", "HEAD"]);
    await runGit(repo, ["update-index", "--cacheinfo", `160000,${t3Sha2},t3code`]);

    const realGit = (await spawnAsync("which", ["git"], { env: cleanBaseEnv })).stdout.trim();
    writeFileSync(
      join(fakeBin, "git"),
      `#!/usr/bin/env bash
if [ "\${OG_LOG_GIT:-0}" = "1" ] && [ "\${1:-}" = "ls-tree" ]; then
  echo "git-ls-tree" >> ${JSON.stringify(eventsLog)}
fi
exec ${JSON.stringify(realGit)} "$@"
`,
      { mode: 0o755 },
    );

    const runEnv = { ...gitEnv, PATH: `${fakeBin}:${gitEnv.PATH || ""}`, OG_LOG_GIT: "1" };
    const plan = buildPreflightPlan(repo, ["docs/guide.md", "t3code"], { baseRef: baseSha, env: gitEnv });
    const docCheck = plan.find((c) => c.id === "doc-links-and-headers");
    const t3Check = plan.find((c) => c.id === "t3code-preflight");
    assert.ok(docCheck && t3Check);

    const lim = createConcurrencyLimiter(1);
    await awaitAllSettledOrThrow([
      docCheck.asyncRunner(repo, { env: runEnv, runLimited: lim }),
      t3Check.asyncRunner(repo, { env: runEnv, runLimited: lim }),
    ]);
    const events = readFileSyncSafe(eventsLog).trim().split("\n").filter(Boolean);
    const docEndIdx = events.indexOf("doc-end");
    const firstGitIdx = events.indexOf("git-ls-tree");
    assert.ok(docEndIdx >= 0 && firstGitIdx > docEndIdx, `t3code git preparation overlapped doc check: ${JSON.stringify(events)}`);
  } finally {
    rmSync(work, { recursive: true, force: true });
  }
});

test("check-audit-labels.mjs shares direct contract module and passes full OpenAPI YAML + Go lexer boundary matrix", async () => {
  assert.equal(checkAuditLabels, checkAuditLabelsDirect, "check-audit-labels.mjs must re-export shared audit-labels-contract.mjs");

  const realRes = checkAuditLabels(repoRoot);
  assert.equal(realRes.ok, true, `real repo audit labels failed: ${realRes.problems.join("; ")}`);
  assert.ok(realRes.counts.openApiWriteOps > 200);
  assert.ok(realRes.counts.goActions > 50);
  assert.ok(realRes.counts.goResourceTypes > 20);

  // 1) OpenAPI YAML parser boundary matrix: inline trailing comments (# ...), quoted scalars, block & flow tags, CRLF.
  const parsedYaml = parseOpenApiWriteOps(
    [
      "paths: # root comment",
      '  "/v1/items": # quoted path',
      "    post: # new write op",
      "      operationId: createItem # trailing comment",
      "      tags: [items, 'billing-items'] # inline tags comment",
      "    patch: # update",
      '      operationId: "patchItem" # quoted op',
      "      tags: # block list",
      "        - domains # mapped tag",
      "        - \"api-keys\" # quoted block item",
      "    get: # read op must still collect tags, not write opId",
      "      operationId: listItems # read only",
      "      tags: [read-only-tag]",
      "components: # end paths",
      "  schemas:",
      "    post:",
      "      operationId: notAnOp",
    ].join("\r\n") + "\r\n",
  );
  assert.deepEqual([...parsedYaml.opIds].sort(), ["createItem", "patchItem"]);
  assert.deepEqual([...parsedYaml.tags].sort(), ["api-keys", "billing-items", "domains", "items", "read-only-tag"]);

  // 2) Go audit.Entry{...} balanced-brace + lexer boundary matrix:
  //    - nested composite literals before Action/ResourceType (including a nested map key "Action": "fakeNested")
  //    - raw backtick strings
  //    - escaped quotes and closing braces inside interpreted strings
  //    - line/block comments and string literals containing fake audit.Entry{...}
  //    - inline comments inside audit.Entry{...}
  const goMatrixSrc = [
    "package service",
    '// audit.Entry{Action: "fakeLineComment", ResourceType: "fakeLineType"}',
    '/* audit.Entry{Action: "fakeBlockComment", ResourceType: "fakeBlockType"} */',
    'const fakeStr = `audit.Entry{Action: "fakeRawStr", ResourceType: "fakeRawType"}`',
    'const fakeInterp = "audit.Entry{Action: \\"fakeInterpStr\\", ResourceType: \\"fakeInterpType\\"}"',
    "func f() {",
    "  _ = audit.Entry{",
    '    Metadata: map[string]any{"Action": "fakeNested", "k": struct{}{}, "brace": "}\\""},',
    '    /* comment */ Action: "nestedAction", // trailing',
    '    ResourceType: "nested_type",',
    "  }",
    "  _ = audit.Entry{",
    "    Params: map[string]any{",
    '      "nonAudit": struct{ Action, ResourceType string }{Action: "fakeStructAction", ResourceType: "fake_struct_type"},',
    '      "inner": audit.Entry{',
    '        Action: "innerNestedEntryAction",',
    '        ResourceType: "inner_nested_type",',
    "      },",
    "    },",
    '    Action: "outerWithNestedEntryAction",',
    '    ResourceType: "outer_nested_type",',
    "  }",
    "  _ = audit.Entry{",
    "    Action: `rawBacktickAction`,",
    "    ResourceType: `raw_backtick_type`,",
    "  }",
    "  _ = audit.Entry{",
    '    Detail: "escaped \\" } quote",',
    '    Action: "afterEscapedBrace",',
    "  }",
    "}",
  ].join("\n");
  const goCollected = collectGoAuditLiteralsFromSource(goMatrixSrc);
  assert.deepEqual(
    [...goCollected.actions].sort(),
    [
      "afterEscapedBrace",
      "innerNestedEntryAction",
      "nestedAction",
      "outerWithNestedEntryAction",
      "rawBacktickAction",
    ],
  );
  assert.deepEqual(
    [...goCollected.resourceTypes].sort(),
    ["inner_nested_type", "nested_type", "outer_nested_type", "raw_backtick_type"],
  );

  // 3) End-to-end fixture matrix (missing keys, whitespace-only values, prototype keys, missing OpenAPI/locale files).
  const work = mkdtempSync(join(tmpdir(), "og-audit-labels-"));
  try {
    mkdirSync(join(work, "server/api"), { recursive: true });
    mkdirSync(join(work, "server/internal/service"), { recursive: true });
    mkdirSync(join(work, "admin-web/src/i18n/locales/en-US"), { recursive: true });
    mkdirSync(join(work, "admin-web/src/i18n/locales/zh-CN"), { recursive: true });

    const writeFixture = ({ enActions, zhActions, enTypes, zhTypes, goSrc, openApiSrc }) => {
      writeFileSync(
        join(work, "server/api/openapi.yaml"),
        openApiSrc ??
          [
            "paths:",
            "  /v1/items:",
            "    post: # new",
            "      operationId: createItem # op comment",
            "      tags: [items]",
            "    get:",
            "      operationId: listItems",
            "      tags: [domains]",
          ].join("\n") + "\n",
      );
      writeFileSync(join(work, "server/internal/service/item.go"), goSrc);
      writeFileSync(
        join(work, "admin-web/src/i18n/locales/en-US/audit.json"),
        JSON.stringify({ actions: enActions, resourceTypes: enTypes }),
      );
      writeFileSync(
        join(work, "admin-web/src/i18n/locales/zh-CN/audit.json"),
        JSON.stringify({ actions: zhActions, resourceTypes: zhTypes }),
      );
    };

    const validGoSrc = [
      "package service",
      "func f() {",
      '  _ = audit.Entry{Metadata: map[string]any{}, Action: "createItem", ResourceType: `item`}',
      "}",
    ].join("\n");
    const opts = {
      minOpIds: 0,
      minGoActions: 0,
      minGoResourceTypes: 0,
    };
    const allDynamicEn = Object.fromEntries(DYNAMIC_SYSTEM_ACTIONS.map((a) => [a, `EN ${a}`]));
    const allDynamicZh = Object.fromEntries(DYNAMIC_SYSTEM_ACTIONS.map((a) => [a, `ZH ${a}`]));
    const sampleDynamic = DYNAMIC_SYSTEM_ACTIONS[0];

    writeFixture({
      enActions: { ...allDynamicEn, createItem: "Create item" },
      zhActions: { ...allDynamicZh, createItem: "创建条目" },
      enTypes: { item: "Item", tenant_domain: "Tenant domain" },
      zhTypes: { item: "条目", tenant_domain: "租户域名" },
      goSrc: validGoSrc,
    });
    const okRes = checkAuditLabels(work, opts);
    assert.equal(okRes.ok, true, `expected synthetic fixture pass: ${okRes.problems.join("; ")}`);

    // Missing action after nested composite literal must be caught (not truncated by nested `}`).
    writeFixture({
      enActions: { ...allDynamicEn, createItem: "Create item" },
      zhActions: { ...allDynamicZh, createItem: "创建条目" },
      enTypes: { item: "Item", tenant_domain: "Tenant domain" },
      zhTypes: { item: "条目", tenant_domain: "租户域名" },
      goSrc: 'package service\nfunc f() { _ = audit.Entry{Metadata: map[string]any{}, Action: "missingAfterNested"} }\n',
    });
    const nestedMissRes = checkAuditLabels(work, opts);
    assert.equal(nestedMissRes.ok, false);
    assert.ok(nestedMissRes.problems.some((p) => p.includes("missingAfterNested")));

    // Raw backtick Action literal missing from locale must fail closed.
    writeFixture({
      enActions: { ...allDynamicEn, createItem: "Create item" },
      zhActions: { ...allDynamicZh, createItem: "创建条目" },
      enTypes: { item: "Item", tenant_domain: "Tenant domain" },
      zhTypes: { item: "条目", tenant_domain: "租户域名" },
      goSrc: "package service\nfunc f() { _ = audit.Entry{Action: `missingRawBacktick`, ResourceType: `missing_raw_type`} }\n",
    });
    const rawMissRes = checkAuditLabels(work, opts);
    assert.equal(rawMissRes.ok, false);
    assert.ok(rawMissRes.problems.some((p) => p.includes("missingRawBacktick")));
    assert.ok(rawMissRes.problems.some((p) => p.includes("missing_raw_type")));

    // Prototype key "toString" must NOT falsely pass as a defined action label.
    writeFixture({
      enActions: { ...allDynamicEn, createItem: "Create item" },
      zhActions: { ...allDynamicZh, createItem: "创建条目" },
      enTypes: { item: "Item", tenant_domain: "Tenant domain" },
      zhTypes: { item: "条目", tenant_domain: "租户域名" },
      goSrc: 'package service\nfunc f() { _ = audit.Entry{Action: "toString", ResourceType: "item"} }\n',
    });
    const protoRes = checkAuditLabels(work, opts);
    assert.equal(protoRes.ok, false);
    assert.ok(protoRes.problems.some((p) => p.includes("toString")));

    // Missing zh-CN dynamic key and whitespace-only value must fail closed.
    const zhMissingSample = { ...allDynamicZh, createItem: "创建条目" };
    delete zhMissingSample[sampleDynamic];
    writeFixture({
      enActions: { ...allDynamicEn, createItem: "   " },
      zhActions: zhMissingSample,
      enTypes: { item: "Item", tenant_domain: "Tenant domain" },
      zhTypes: { item: "条目", tenant_domain: "租户域名" },
      goSrc: validGoSrc,
    });
    const missingDynamic = checkAuditLabels(work, opts);
    assert.equal(missingDynamic.ok, false);
    assert.ok(missingDynamic.problems.some((p) => p.includes("en-US") && p.includes("createItem")));
    assert.ok(missingDynamic.problems.some((p) => p.includes(`missing dynamic system action ${sampleDynamic}`)));

    // Missing OpenAPI file must throw (fail closed).
    rmSync(join(work, "server/api/openapi.yaml"));
    assert.throws(() => checkAuditLabels(work, opts));
  } finally {
    rmSync(work, { recursive: true, force: true });
  }
});

test("admin-web-preflight prefers direct node_modules/.bin/tsgo with tsc and pnpm fallbacks and BLOCKED semantics", async () => {
  const work = mkdtempSync(join(tmpdir(), "og-admin-direct-bin-"));
  try {
    mkdirSync(join(work, "admin-web/node_modules/.bin"), { recursive: true });
    mkdirSync(join(work, "admin-web/scripts"), { recursive: true });
    mkdirSync(join(work, "admin-web/src"), { recursive: true });
    const fakeBin = join(work, "fake-bin");
    mkdirSync(fakeBin, { recursive: true });

    const callLog = join(work, "calls.log");
    writeFileSync(join(work, "admin-web/scripts/check-i18n.mjs"), "process.exit(0);\n");
    writeFileSync(join(work, "admin-web/scripts/check-audit-labels.mjs"), "process.exit(0);\n");
    writeFileSync(join(work, "admin-web/scripts/audit-labels-contract.mjs"), "export {};\n");
    writeFileSync(join(work, "admin-web/src/App.tsx"), "export const App = () => null;\n");
    writeFileSync(join(work, "admin-web/src/conventions.test.ts"), "export {};\n");
    writeFileSync(
      join(work, "admin-web/node_modules/.bin/tsgo"),
      `#!/usr/bin/env bash\necho "direct-tsgo $*" >> ${JSON.stringify(callLog)}\n`,
      { mode: 0o755 },
    );
    writeFileSync(
      join(work, "admin-web/node_modules/.bin/tsc"),
      `#!/usr/bin/env bash\necho "direct-tsc $*" >> ${JSON.stringify(callLog)}\n`,
      { mode: 0o755 },
    );
    writeFileSync(
      join(work, "admin-web/node_modules/.bin/vp"),
      `#!/usr/bin/env bash\necho "direct-vp $*" >> ${JSON.stringify(callLog)}\n`,
      { mode: 0o755 },
    );
    writeFileSync(
      join(fakeBin, "pnpm"),
      `#!/usr/bin/env bash\necho "pnpm $*" >> ${JSON.stringify(callLog)}\n`,
      { mode: 0o755 },
    );
    writeFileSync(
      join(fakeBin, "node"),
      `#!/usr/bin/env bash\nexec ${JSON.stringify(process.execPath)} "$@"\n`,
      { mode: 0o755 },
    );

    const plan = buildPreflightPlan(work, ["admin-web/src/App.tsx"]);
    const adminCheck = plan.find((c) => c.id === "admin-web-preflight");
    assert.ok(adminCheck);

    // Missing pnpm on PATH must remain BLOCKED (fail closed).
    assert.equal(adminCheck.runner(work, { env: { PATH: "" } }).status, "BLOCKED");

    // With executable .bin/{tsgo,tsc,vp}, direct tsgo is preferred over tsc without pnpm wrapper overhead.
    const tsgoRes = adminCheck.runner(work, { env: { ...cleanBaseEnv, PATH: `${fakeBin}:${cleanBaseEnv.PATH || ""}` } });
    assert.equal(tsgoRes.status, "PASS", `direct tsgo bin run failed: ${tsgoRes.reason}`);
    const tsgoLines = readFileSyncSafe(callLog).trim().split("\n").filter(Boolean);
    assert.ok(tsgoLines.some((l) => l === "direct-tsgo --noEmit"), `expected direct tsgo: ${tsgoLines}`);
    assert.equal(tsgoLines.some((l) => l === "direct-tsc --noEmit"), false, `unexpected tsc when tsgo present: ${tsgoLines}`);
    assert.ok(tsgoLines.some((l) => l.startsWith("direct-vp lint ")), `expected direct vp lint: ${tsgoLines}`);
    assert.ok(tsgoLines.some((l) => l.startsWith("direct-vp fmt --check ")), `expected direct vp fmt: ${tsgoLines}`);
    assert.ok(tsgoLines.some((l) => l.startsWith("direct-vp test run --passWithNoTests")), `expected direct vp test: ${tsgoLines}`);
    assert.equal(tsgoLines.some((l) => l.startsWith("pnpm ")), false, `unexpected pnpm wrapper calls: ${tsgoLines}`);

    // Removing .bin/tsgo falls back to direct .bin/tsc.
    rmSync(join(work, "admin-web/node_modules/.bin/tsgo"));
    writeFileSync(callLog, "");
    const directRes = adminCheck.runner(work, { env: { ...cleanBaseEnv, PATH: `${fakeBin}:${cleanBaseEnv.PATH || ""}` } });
    assert.equal(directRes.status, "PASS", `direct tsc fallback failed: ${directRes.reason}`);
    const logLines = readFileSyncSafe(callLog).trim().split("\n").filter(Boolean);
    assert.ok(logLines.some((l) => l === "direct-tsc --noEmit"), `expected direct tsc fallback: ${logLines}`);
    assert.equal(logLines.some((l) => l.startsWith("pnpm ")), false, `unexpected pnpm wrapper calls: ${logLines}`);

    // Removing .bin shims transparently falls back to pnpm.
    rmSync(join(work, "admin-web/node_modules/.bin"), { recursive: true, force: true });
    writeFileSync(callLog, "");
    const fallbackRes = adminCheck.runner(work, { env: { ...cleanBaseEnv, PATH: `${fakeBin}:${cleanBaseEnv.PATH || ""}` } });
    assert.equal(fallbackRes.status, "PASS", `pnpm fallback failed: ${fallbackRes.reason}`);
    const fbLines = readFileSyncSafe(callLog).trim().split("\n").filter(Boolean);
    assert.ok(fbLines.some((l) => l === "pnpm -C admin-web typecheck"), `expected pnpm fallback: ${fbLines}`);

    // Deleting admin-web/scripts/check-audit-labels.mjs in a mixed Go + Admin Web PR must FAIL closed in BOTH sync and async runners.
    rmSync(join(work, "admin-web/scripts/check-audit-labels.mjs"));
    const mixedPlan = buildPreflightPlan(work, [
      "server/internal/service/custom_image.go",
      "admin-web/scripts/check-audit-labels.mjs",
    ]);
    const mixedAdminCheck = mixedPlan.find((c) => c.id === "admin-web-preflight");
    assert.ok(mixedAdminCheck, "mixed Go + deleted admin-web checker PR must schedule admin-web-preflight");
    const syncMissingRes = mixedAdminCheck.runner(work, {
      env: { ...cleanBaseEnv, PATH: `${fakeBin}:${cleanBaseEnv.PATH || ""}` },
    });
    assert.equal(syncMissingRes.status, "FAIL", `sync mixed PR must FAIL when check-audit-labels.mjs is deleted: ${JSON.stringify(syncMissingRes)}`);
    assert.match(syncMissingRes.reason, /check-audit-labels\.mjs/);
    const asyncMissingRes = await mixedAdminCheck.asyncRunner(work, {
      env: { ...cleanBaseEnv, PATH: `${fakeBin}:${cleanBaseEnv.PATH || ""}` },
    });
    assert.equal(asyncMissingRes.status, "FAIL", `async mixed PR must FAIL when check-audit-labels.mjs is deleted: ${JSON.stringify(asyncMissingRes)}`);
    assert.match(asyncMissingRes.reason, /check-audit-labels\.mjs/);
  } finally {
    rmSync(work, { recursive: true, force: true });
  }
});

test("t3code-fast-check.sh enforces bounded NODE_OPTIONS heap, --maxWorkers, and T3_FAST_CHECK_JOBS concurrency cap", async () => {
  const work = mkdtempSync(join(tmpdir(), "og-t3-fast-budget-"));
  try {
    const outerRepo = join(work, "outer");
    const t3Dir = join(outerRepo, "t3code");
    const binDir = join(work, "bin");
    const vpLog = join(work, "vp.log");
    const envLog = join(work, "env.log");
    const eventsDir = join(work, "events");
    const killWrapperPidFile = join(work, "kill-wrapper.pid");
    const killDescPidFile = join(work, "kill-desc.pid");
    const sigDescPidFile = join(work, "sig-desc.pid");
    mkdirSync(join(outerRepo, "scripts"), { recursive: true });
    mkdirSync(join(t3Dir, "node_modules/.bin"), { recursive: true });
    mkdirSync(join(t3Dir, "apps/web/src"), { recursive: true });
    mkdirSync(binDir, { recursive: true });
    mkdirSync(eventsDir, { recursive: true });
    writeFileSync(
      join(outerRepo, "scripts/t3code-fast-check.sh"),
      readFileSyncSafe(join(repoRoot, "scripts/t3code-fast-check.sh")),
      { mode: 0o755 },
    );
    writeFileSync(join(t3Dir, "apps/web/src/Foo.tsx"), "export const Foo = () => <div />;\n");
    writeFileSync(join(t3Dir, "apps/web/src/Foo.test.tsx"), "export {};\n");
    writeFileSync(join(t3Dir, "apps/web/src/reactCompilerCoverage.test.ts"), "export {};\n");
    mkdirSync(join(t3Dir, "scripts"), { recursive: true });
    mkdirSync(join(t3Dir, "packages/opengent-i18n/src"), { recursive: true });
    writeFileSync(join(t3Dir, "scripts/i18n-check.ts"), "export {};\n");
    writeFileSync(join(t3Dir, "packages/opengent-i18n/src/index.ts"), "export const x = 1;\n");

    const gitEnv = sanitizedGitEnv(process.env);
    const initGit = async (dir) => {
      assert.equal((await spawnAsync("git", ["init", "-q", "-b", "main"], { cwd: dir, env: gitEnv })).status, 0);
      assert.equal((await spawnAsync("git", ["config", "user.email", "test@example.com"], { cwd: dir, env: gitEnv })).status, 0);
      assert.equal((await spawnAsync("git", ["config", "user.name", "Test"], { cwd: dir, env: gitEnv })).status, 0);
      assert.equal((await spawnAsync("git", ["add", "-A"], { cwd: dir, env: gitEnv })).status, 0);
      assert.equal((await spawnAsync("git", ["commit", "-q", "-m", "init"], { cwd: dir, env: gitEnv })).status, 0);
    };
    await initGit(t3Dir);
    await initGit(outerRepo);

    writeFileSync(
      join(binDir, "node"),
      `#!/usr/bin/env bash
if [ "\${1:-}" = "-p" ]; then echo "26"; exit 0; fi
if [ "\${1:-}" = "-v" ]; then echo "v26.15.1"; exit 0; fi
exec ${JSON.stringify(process.execPath)} "$@"
`,
      { mode: 0o755 },
    );

    writeFileSync(
      join(t3Dir, "node_modules/.bin/vp"),
      `#!/usr/bin/env bash
set -euo pipefail
line="vp"
for a in "$@"; do line+=" [$a]"; done
printf '%s\\n' "$line" >> "${vpLog}"
printf 'NODE_OPTIONS=%s\\n' "\${NODE_OPTIONS:-}" >> "${envLog}"
if [ "\${TRACK_EVENTS:-0}" = "1" ]; then
  tag="\${1:-other}"
  if [ "$tag" = "test" ] && [[ "$*" == *"reactCompilerCoverage"* ]]; then
    tag="compiler"
  fi
  evfile="${eventsDir}/\${tag}.ev"
  now_ms=$(${JSON.stringify(process.execPath)} -e 'process.stdout.write(String(Date.now()))')
  printf 'START %s %s\\n' "$now_ms" "$tag" > "$evfile"
  case "$tag" in
    fmt) sleep 0.08 ;;
    lint) sleep 0.55 ;;
    test) sleep 0.20 ;;
    compiler) sleep 0.15 ;;
  esac
  end_ms=$(${JSON.stringify(process.execPath)} -e 'process.stdout.write(String(Date.now()))')
  printf 'END %s %s\\n' "$end_ms" "$tag" >> "$evfile"
fi
if [ "\${SIMULATE_SIGKILL_WRAPPER:-0}" = "1" ] && [ "\${1:-}" = "lint" ]; then
  sleep 30 &
  printf '%s\\n' "$!" > "${killDescPidFile}.tmp"
  mv "${killDescPidFile}.tmp" "${killDescPidFile}"
  printf '%s\\n' "$PPID" > "${killWrapperPidFile}.tmp"
  mv "${killWrapperPidFile}.tmp" "${killWrapperPidFile}"
  wait
  exit 0
fi
if [ "\${HANG_ON_LINT:-0}" = "1" ] && [ "\${1:-}" = "lint" ]; then
  sleep 30 &
  printf '%s\\n' "$!" > "${sigDescPidFile}.tmp"
  mv "${sigDescPidFile}.tmp" "${sigDescPidFile}"
  wait
  exit 0
fi
exit 0
`,
      { mode: 0o755 },
    );

    const baseEnv = { ...cleanBaseEnv, PATH: `${binDir}:${cleanBaseEnv.PATH || ""}` };
    delete baseEnv.NODE_OPTIONS;
    delete baseEnv.T3_FAST_CHECK_NODE_HEAP_MB;
    delete baseEnv.T3_FAST_CHECK_MAX_WORKERS;
    delete baseEnv.T3_FAST_CHECK_JOBS;
    delete baseEnv.T3_FAST_CHECK_SERIAL;

    // 1) Invalid, zero-padded, or overflow env vars fail closed with exit 2 (BLOCKED).
    for (const [k, v] of [
      ["T3_FAST_CHECK_NODE_HEAP_MB", "abc"],
      ["T3_FAST_CHECK_NODE_HEAP_MB", "00"],
      ["T3_FAST_CHECK_NODE_HEAP_MB", "01"],
      ["T3_FAST_CHECK_NODE_HEAP_MB", "99999999999999999999"],
      ["T3_FAST_CHECK_JOBS", "0"],
      ["T3_FAST_CHECK_JOBS", "00"],
      ["T3_FAST_CHECK_JOBS", "01"],
      ["T3_FAST_CHECK_JOBS", "65"],
      ["T3_FAST_CHECK_JOBS", "99999999999999999999"],
      ["T3_FAST_CHECK_JOBS", "-1"],
      ["T3_FAST_CHECK_MAX_WORKERS", "bad"],
      ["T3_FAST_CHECK_MAX_WORKERS", "00"],
      ["T3_FAST_CHECK_MAX_WORKERS", "257"],
    ]) {
      const bad = await spawnAsync("bash", ["scripts/t3code-fast-check.sh", "--dry-run", "apps/web/src/Foo.tsx"], {
        cwd: outerRepo,
        env: { ...baseEnv, [k]: v },
        encoding: "utf8",
      });
      assert.equal(bad.status, 2, `${k}=${v} must fail closed with exit 2, got ${bad.status}: ${bad.stderr}`);
    }

    // 2) Default injects --max-old-space-size=4096 and passes --maxWorkers to both tests and compiler steps.
    writeFileSync(vpLog, "");
    writeFileSync(envLog, "");
    const defRun = await spawnAsync(
      "bash",
      ["scripts/t3code-fast-check.sh", "apps/web/src/Foo.tsx"],
      { cwd: outerRepo, env: { ...baseEnv, T3_FAST_CHECK_MAX_WORKERS: "3" }, encoding: "utf8" },
    );
    assert.equal(defRun.status, 0, defRun.stderr);
    assert.match(defRun.stdout, /heap_mb=4096\b/);
    const vpOut = readFileSyncSafe(vpLog);
    assert.match(vpOut, /^vp \[test\] \[run\] \[--maxWorkers=3\] \[\.\/apps\/web\/src\/Foo\.test\.tsx\]$/m);
    assert.match(vpOut, /^vp \[test\] \[run\] \[--maxWorkers=3\] \[\.\/apps\/web\/src\/reactCompilerCoverage\.test\.ts\] \[-t\]/m);
    assert.match(readFileSyncSafe(envLog), /NODE_OPTIONS=--max-old-space-size=4096/);

    // 3) Table-driven NODE_OPTIONS caller heap override preservation (hyphens, underscores, quoted tokens, repeated flags).
    for (const callerNodeOpts of [
      "--max-old-space-size=8192 --trace-warnings",
      "--max_old_space_size=8192",
      '"--max-old-space-size=8192"',
      '"--max_old_space_size=8192" --trace-warnings',
      "--max-old-space-size=2048 --max-old-space-size=8192",
    ]) {
      writeFileSync(envLog, "");
      const customHeap = await spawnAsync(
        "bash",
        ["scripts/t3code-fast-check.sh", "apps/web/src/Foo.tsx"],
        { cwd: outerRepo, env: { ...baseEnv, NODE_OPTIONS: callerNodeOpts }, encoding: "utf8" },
      );
      assert.equal(customHeap.status, 0, `${callerNodeOpts}: ${customHeap.stderr}`);
      assert.match(customHeap.stdout, /heap_mb=caller\b/, `${callerNodeOpts}: expected heap_mb=caller metadata`);
      const loggedEnv = readFileSyncSafe(envLog);
      assert.ok(loggedEnv.includes(`NODE_OPTIONS=${callerNodeOpts}`), `${callerNodeOpts}: caller NODE_OPTIONS altered:\n${loggedEnv}`);
      assert.equal(loggedEnv.includes("4096"), false, `${callerNodeOpts}: must not inject default 4096:\n${loggedEnv}`);
    }

    writeFileSync(envLog, "");
    const appendHeap = await spawnAsync(
      "bash",
      ["scripts/t3code-fast-check.sh", "apps/web/src/Foo.tsx"],
      { cwd: outerRepo, env: { ...baseEnv, NODE_OPTIONS: "--trace-warnings", T3_FAST_CHECK_NODE_HEAP_MB: "3072" }, encoding: "utf8" },
    );
    assert.equal(appendHeap.status, 0, appendHeap.stderr);
    assert.match(appendHeap.stdout, /heap_mb=3072\b/);
    assert.match(readFileSyncSafe(envLog), /NODE_OPTIONS=--trace-warnings --max-old-space-size=3072/);

    // 4) T3_FAST_CHECK_MAX_WORKERS=0 omits --maxWorkers; T3_FAST_CHECK_NODE_HEAP_MB=0 omits heap flag.
    writeFileSync(vpLog, "");
    writeFileSync(envLog, "");
    const disabledRun = await spawnAsync(
      "bash",
      ["scripts/t3code-fast-check.sh", "apps/web/src/Foo.tsx"],
      { cwd: outerRepo, env: { ...baseEnv, T3_FAST_CHECK_MAX_WORKERS: "0", T3_FAST_CHECK_NODE_HEAP_MB: "0" }, encoding: "utf8" },
    );
    assert.equal(disabledRun.status, 0, disabledRun.stderr);
    assert.equal(disabledRun.stdout.includes("heap_mb="), false);
    assert.equal(readFileSyncSafe(vpLog).includes("--maxWorkers"), false);
    assert.equal(readFileSyncSafe(envLog).includes("--max-old-space-size"), false);

    // 5) Deterministic event-stream proof: T3_FAST_CHECK_JOBS=2 achieves exact max concurrency 2,
    //    never exceeds 2, and reuses the slot freed by quick `fmt` while slower `lint` is still active.
    const boundedRun = await spawnAsync(
      "bash",
      ["scripts/t3code-fast-check.sh", "apps/web/src/Foo.tsx"],
      { cwd: outerRepo, env: { ...baseEnv, T3_FAST_CHECK_JOBS: "2", TRACK_EVENTS: "1" }, encoding: "utf8" },
    );
    assert.equal(boundedRun.status, 0, boundedRun.stderr);
    const intervals = new Map();
    const timeline = [];
    for (const fname of readdirSync(eventsDir)) {
      const lines = readFileSyncSafe(join(eventsDir, fname)).trim().split("\n");
      const [, sMs, tag] = lines[0].split(" ");
      const [, eMs] = lines[1].split(" ");
      intervals.set(tag, { start: Number(sMs), end: Number(eMs) });
      timeline.push({ t: Number(sMs), delta: 1 });
      timeline.push({ t: Number(eMs), delta: -1 });
    }
    timeline.sort((a, b) => a.t - b.t || a.delta - b.delta);
    let cur = 0;
    let peak = 0;
    for (const ev of timeline) {
      cur += ev.delta;
      if (cur > peak) peak = cur;
    }
    assert.equal(peak, 2, `expected exact peak concurrency 2, got ${peak} (${JSON.stringify([...intervals.entries()])})`);
    assert.ok(
      intervals.get("test").start < intervals.get("lint").end,
      `expected test step to start in freed fmt slot while lint was still running: ${JSON.stringify([...intervals.entries()])}`,
    );

    // 6) Externally SIGKILLed step wrapper without .done must clean up its surviving process group and exit 1.
    const readPid = (p) => {
      if (!existsSync(p)) return null;
      const raw = readFileSyncSafe(p).trim();
      return /^[1-9][0-9]*$/.test(raw) ? Number(raw) : null;
    };
    {
      const child = spawn("bash", ["scripts/t3code-fast-check.sh", "apps/web/src/Foo.tsx"], {
        cwd: outerRepo,
        env: { ...baseEnv, T3_FAST_CHECK_JOBS: "2", SIMULATE_SIGKILL_WRAPPER: "1" },
        stdio: "ignore",
      });
      let wrapPid = null;
      let descPid = null;
      try {
        const deadline = Date.now() + 5000;
        while (Date.now() < deadline) {
          wrapPid = readPid(killWrapperPidFile);
          descPid = readPid(killDescPidFile);
          if (wrapPid && descPid) break;
          await new Promise((r) => setTimeout(r, 30));
        }
        assert.ok(wrapPid && descPid, "wrapper and descendant PIDs were not recorded");
        process.kill(wrapPid, "SIGKILL");
        const done = await new Promise((resolveDone) => {
          const t = setTimeout(() => resolveDone({ timedOut: true, code: null }), 5000);
          child.once("close", (code) => {
            clearTimeout(t);
            resolveDone({ timedOut: false, code });
          });
        });
        assert.equal(done.timedOut, false, "runner hung after wrapper SIGKILL");
        assert.equal(done.code, 1, `expected exit 1 after wrapper SIGKILL, got ${done.code}`);
        await new Promise((r) => setTimeout(r, 80));
        let descAlive = true;
        try {
          process.kill(descPid, 0);
        } catch {
          descAlive = false;
        }
        assert.equal(descAlive, false, `descendant pid ${descPid} survived wrapper SIGKILL`);
      } finally {
        if (child.exitCode === null && child.signalCode === null) {
          try { child.kill("SIGKILL"); } catch {}
        }
        if (descPid) {
          try { process.kill(descPid, "SIGKILL"); } catch {}
        }
      }
    }

    // 7) Signal supervision across JOBS=1, SERIAL=1, and default parallel scheduler (INT, TERM, HUP).
    const expectedCodes = { SIGINT: 130, SIGTERM: 143, SIGHUP: 129 };
    for (const [modeLabel, modeEnv] of [
      ["JOBS=1", { T3_FAST_CHECK_JOBS: "1" }],
      ["SERIAL=1", { T3_FAST_CHECK_SERIAL: "1" }],
      ["DEFAULT_PARALLEL", { T3_FAST_CHECK_JOBS: "2" }],
    ]) {
      for (const sig of ["SIGINT", "SIGTERM", "SIGHUP"]) {
        rmSync(sigDescPidFile, { force: true });
        const child = spawn("bash", ["scripts/t3code-fast-check.sh", "apps/web/src/Foo.tsx"], {
          cwd: outerRepo,
          env: { ...baseEnv, ...modeEnv, HANG_ON_LINT: "1" },
          stdio: "ignore",
        });
        let descPid = null;
        try {
          const deadline = Date.now() + 5000;
          while (Date.now() < deadline) {
            descPid = readPid(sigDescPidFile);
            if (descPid) break;
            await new Promise((r) => setTimeout(r, 30));
          }
          assert.ok(descPid !== null, `${modeLabel}/${sig}: descendant did not start`);
          const t0 = Date.now();
          child.kill(sig);
          const closed = await new Promise((resolveDone) => {
            const t = setTimeout(() => resolveDone({ timedOut: true, code: null, signal: null }), 5000);
            child.once("close", (code, signal) => {
              clearTimeout(t);
              resolveDone({ timedOut: false, code, signal });
            });
          });
          assert.equal(closed.timedOut, false, `${modeLabel}/${sig}: timed out waiting for exit`);
          assert.ok(Date.now() - t0 < 4000, `${modeLabel}/${sig}: took too long to terminate`);
          assert.ok(
            closed.signal === sig || closed.code === expectedCodes[sig],
            `${modeLabel}/${sig}: unexpected exit code=${closed.code} signal=${closed.signal}`,
          );
          await new Promise((r) => setTimeout(r, 80));
          let alive = true;
          try {
            process.kill(descPid, 0);
          } catch {
            alive = false;
          }
          assert.equal(alive, false, `${modeLabel}/${sig}: descendant pid ${descPid} survived`);
        } finally {
          if (child.exitCode === null && child.signalCode === null) {
            try { child.kill("SIGKILL"); } catch {}
          }
          if (descPid) {
            try { process.kill(descPid, "SIGKILL"); } catch {}
          }
        }
      }
    }

    // 8) Deterministic TOCTOU test on real reap_finished_slots(): if wrapper writes .done and exits 0
    //    between the initial `[ -f ...done ]` check and `kill -0`, exit status 0 must be preserved without killing the group.
    const scriptText = readFileSyncSafe(join(outerRepo, "scripts/t3code-fast-check.sh"));
    const fnMatch = scriptText.match(/reap_finished_slots\(\) \{[\s\S]*?\n  \}/);
    assert.ok(fnMatch, "failed to extract reap_finished_slots from t3code-fast-check.sh");
    const toctouProbe = await spawnAsync(
      "bash",
      [
        "-c",
        `set -euo pipefail
RUN_TMPDIR="${work}/toctou"
mkdir -p "$RUN_TMPDIR"
killed_group=0
terminate_single_group() { killed_group=1; }
remove_step_pid() { :; }
${fnMatch[0]}
( exit 0 ) &
pid=$!
wait_ready=0
ACTIVE_SLOTS=("$pid:lint:0")
STEP_RCS_BY_INDEX=("")
kill() {
  : >"$RUN_TMPDIR/step-lint.done"
  return 1
}
reap_finished_slots
printf 'rc=%s killed=%s slots=%s\\n' "\${STEP_RCS_BY_INDEX[0]}" "$killed_group" "\${#ACTIVE_SLOTS[@]}"
`,
      ],
      { cwd: outerRepo, env: baseEnv, encoding: "utf8" },
    );
    assert.equal(toctouProbe.status, 0, toctouProbe.stderr);
    assert.equal(toctouProbe.stdout.trim(), "rc=0 killed=0 slots=0");
  } finally {
    rmSync(work, { recursive: true, force: true });
  }
});
});
