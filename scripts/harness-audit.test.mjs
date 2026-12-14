import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join, resolve } from "node:path";
import test from "node:test";
import { fileURLToPath } from "node:url";

import {
  classifyChangedFiles,
  collectInventory,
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
  assert.deepEqual(inv.productTrack.prdOpenItems, ["#28", "#29", "#30"]);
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
