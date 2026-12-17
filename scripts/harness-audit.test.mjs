import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join, resolve } from "node:path";
import test from "node:test";
import { fileURLToPath } from "node:url";

import {
  analyzeGoCommandWiring,
  classifyChangedFiles,
  collectInventory,
  computePublishImpact,
  evaluateGoBuildExpr,
  buildPreflightPlan,
  EXIT_BLOCKED,
  EXIT_PASS,
  INT_PROFILES,
  parseGitDiffNameStatusZ,
  verifyAllowlistedTests,
} from "./harness-audit.mjs";

const repoRoot = resolve(dirname(fileURLToPath(import.meta.url)), "..");

test("parseGitDiffNameStatusZ parses NUL-delimited add/modify/delete/rename entries", () => {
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

test("verifyAllowlistedTests rejects zero-match false greens and skipped tests", () => {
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

test("classifyChangedFiles maps dual-loop product and codebase surfaces", () => {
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

test("collectInventory extracts real dual-track facts from OpenGent repo", () => {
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

test("CLI returns BLOCKED (exit 2) when --base ref is missing (no silent HEAD~1 fallback)", () => {
  const res = spawnSync(
    process.execPath,
    ["scripts/harness-audit.mjs", "--mode", "changed", "--base", "nonexistent-ref-999999", "--json"],
    { cwd: repoRoot, encoding: "utf8" },
  );
  assert.equal(res.status, EXIT_BLOCKED);
  const parsed = JSON.parse(res.stdout);
  assert.equal(parsed.status, "BLOCKED");
});

test("CLI --mode int --dry-run prints exact allowlist and Fake/Real markers", () => {
  for (const name of Object.keys(INT_PROFILES)) {
    const res = spawnSync(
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

test("buildPreflightPlan routes OpenAPI and Admin Web changes to focused checks", () => {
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

test("buildPreflightPlan ignores deleted Admin Web files in file-level commands", () => {
  const deletedPath = "admin-web/src/features/audit/DeletedWidget.tsx";
  const plan = buildPreflightPlan(repoRoot, [deletedPath]);
  const adminCheck = plan.find((check) => check.id === "admin-web-preflight");
  assert.ok(adminCheck);
  assert.equal(adminCheck.command.includes("DeletedWidget.tsx"), false);
  assert.equal(adminCheck.command.includes("src/conventions.test.ts"), true);
});

test("buildPreflightPlan returns no checks for an empty change set", () => {
  assert.deepEqual(buildPreflightPlan(repoRoot, []), []);
});

test("CLI --mode preflight returns BLOCKED (exit 2) when --base ref is missing", () => {
  const res = spawnSync(
    process.execPath,
    ["scripts/harness-audit.mjs", "--mode", "preflight", "--base", "nonexistent-ref-999999", "--json"],
    { cwd: repoRoot, encoding: "utf8" },
  );
  assert.equal(res.status, EXIT_BLOCKED);
  const parsed = JSON.parse(res.stdout);
  assert.equal(parsed.status, "BLOCKED");
});

test("buildPreflightPlan preserves repo-root-guards alongside subpackage Go checks", () => {
  const plan = buildPreflightPlan(repoRoot, ["Makefile", "server/internal/gateway/preview.go"]);
  const ids = plan.map((check) => check.id);
  assert.ok(ids.includes("go-changed-packages"));
  assert.ok(ids.includes("repo-root-guards"));
  const goCmd = plan.find((check) => check.id === "go-changed-packages").command;
  assert.equal(goCmd.split("cd server &&").length - 1, 1);
});

test("buildPreflightPlan compiles server/test with -c (no TestMain Postgres startup) and falls back to go build on deleted Go packages", () => {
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

test("buildPreflightPlan routes script changes to colocated or full scripts/*.test.mjs suite", () => {
  const colocatedPlan = buildPreflightPlan(repoRoot, ["scripts/harness-audit.mjs"]);
  const colocatedCheck = colocatedPlan.find((check) => check.id === "scripts-node-tests");
  assert.ok(colocatedCheck);
  assert.equal(colocatedCheck.command, "node --test scripts/harness-audit.test.mjs");

  const fallbackPlan = buildPreflightPlan(repoRoot, ["scripts/publish-changed.sh"]);
  const fallbackCheck = fallbackPlan.find((check) => check.id === "scripts-node-tests");
  assert.ok(fallbackCheck);
  assert.equal(fallbackCheck.command.includes("scripts/offline-and-publish.test.mjs"), true);
});

test("preflight runners report BLOCKED when go/pnpm toolchains or v* release tags are missing", () => {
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
    assert.equal(spawnSync("git", ["init", "-q"], { cwd: tmpRepo }).status, 0);
    const untaggedPlan = buildPreflightPlan(tmpRepo, ["server/api/openapi.yaml"]);
    const apiCompatCheck = untaggedPlan.find((item) => item.id === "openapi-and-sdk-go-compat");
    assert.ok(apiCompatCheck);
    const res = apiCompatCheck.runner(tmpRepo, { env: process.env });
    assert.equal(res.status, "BLOCKED");
    assert.match(res.reason, /no v\* release tag/);
  } finally {
    rmSync(tmpRepo, { recursive: true, force: true });
  }
});

test("CLI --mode preflight --dry-run returns structured NOT RUN checks on both clean and diffed trees", () => {
  for (const extraArgs of [[], ["--base", "HEAD~1"]]) {
    const res = spawnSync(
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

test("analyzeGoCommandWiring verifies real repo cmd reachability and catches orphaned production packages", () => {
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
    const checkRes = wiringCheck.runner(tmpRepo, { env: process.env });
    assert.equal(checkRes.status, "FAIL");
    assert.match(checkRes.reason, /internal\/orphan/);
    assert.match(checkRes.reason, /harness:cmd-wiring-exempt/);
  } finally {
    rmSync(tmpRepo, { recursive: true, force: true });
  }
});

test("computePublishImpact surfaces multi-binary deploy targets for shared service files and skillscan routing", () => {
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
