import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { dirname, resolve } from "node:path";
import test from "node:test";
import { fileURLToPath } from "node:url";

import {
  classifyChangedFiles,
  collectInventory,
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
