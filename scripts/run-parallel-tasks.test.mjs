import assert from "node:assert/strict";
import { describe, test } from "node:test";

import {
  buildGenTasks,
  buildLintTasks,
  resolveConcurrency,
  runTasks,
  splitCommandString,
} from "./run-parallel-tasks.mjs";

describe("run-parallel-tasks", { concurrency: true }, () => {
  test("splitCommandString parses simple and quoted commands and rejects invalid inputs", () => {
    assert.deepEqual(splitCommandString("go tool sqlc"), { cmd: "go", args: ["tool", "sqlc"] });
    assert.deepEqual(splitCommandString("'/opt/my tools/buf' --version"), {
      cmd: "/opt/my tools/buf",
      args: ["--version"],
    });
    assert.throws(() => splitCommandString(""));
    assert.throws(() => splitCommandString('go "unterminated'));
  });

  test("resolveConcurrency honors SERIAL=1 and JOBS overrides", () => {
    assert.equal(resolveConcurrency({ SERIAL: "1", JOBS: "4" }), 1);
    assert.equal(resolveConcurrency({ JOBS: "3" }), 3);
    assert.throws(() => resolveConcurrency({ JOBS: "0" }), RangeError);
    assert.throws(() => resolveConcurrency({ JOBS: "abc" }), RangeError);
  });

  test("buildGenTasks preserves Makefile tool overrides and skips unavailable pnpm/uv", () => {
    const full = buildGenTasks("/repo", { SQLC: "/bin/sqlc", BUF: "/bin/buf", CONTROLLER_GEN: "/bin/cgen" }, {
      hasCommand: () => true,
    });
    assert.deepEqual(
      full.tasks.map((t) => t.id),
      [
        "openapi-server",
        "openapi-sdk-go",
        "sqlc",
        "mgdigest",
        "modelmetagen",
        "config-reference",
        "proto",
        "k8s-crd",
        "sdk-typescript",
        "sdk-python",
      ],
    );
    assert.equal(full.tasks.find((t) => t.id === "sqlc").steps[0].cmd, "/bin/sqlc");
    assert.equal(full.tasks.find((t) => t.id === "proto").steps[0].cmd, "/bin/buf");
    assert.equal(full.tasks.find((t) => t.id === "k8s-crd").steps[0].cmd, "/bin/cgen");
    assert.deepEqual(full.skippedMessages, []);

    const noOptional = buildGenTasks("/repo", {}, { hasCommand: () => false });
    assert.equal(noOptional.tasks.some((t) => t.id === "sdk-typescript" || t.id === "sdk-python"), false);
    assert.equal(noOptional.skippedMessages.length, 2);
  });

  test("buildLintTasks deduplicates admin-web comment scanning when pnpm is present", () => {
    const withPnpm = buildLintTasks("/repo", {}, {
      hasCommand: (c) => c === "pnpm" || c === "actionlint",
      pathExists: () => true,
      listDir: () => ["ci.yml", "README.md"],
    });
    const commentStep = withPnpm.tasks.find((t) => t.id === "check-comments").steps[0];
    assert.deepEqual(commentStep.args, ["scripts/check-comments.mjs", "sdk/typescript", "sdk/python"]);
    assert.ok(withPnpm.tasks.some((t) => t.id === "admin-web-lint"));
    assert.ok(withPnpm.tasks.some((t) => t.id === "actionlint"));

    const withoutPnpm = buildLintTasks("/repo", {}, {
      hasCommand: () => false,
      pathExists: () => true,
      listDir: () => [],
    });
    const commentStepNoPnpm = withoutPnpm.tasks.find((t) => t.id === "check-comments").steps[0];
    assert.deepEqual(commentStepNoPnpm.args, ["scripts/check-comments.mjs", "admin-web", "sdk/typescript", "sdk/python"]);
    assert.equal(withoutPnpm.tasks.some((t) => t.id === "admin-web-lint"), false);
  });

  test("runTasks executes tasks concurrently and preserves deterministic result order and error status", async () => {
    const tasks = [
      {
        id: "slow-pass",
        steps: [{ cmd: process.execPath, args: ["-e", "setTimeout(() => console.log('one'), 120)"], cwd: process.cwd() }],
      },
      {
        id: "fast-fail",
        steps: [{ cmd: process.execPath, args: ["-e", "console.error('boom'); process.exit(2)"], cwd: process.cwd() }],
      },
      {
        id: "slow-pass-2",
        steps: [{ cmd: process.execPath, args: ["-e", "setTimeout(() => console.log('three'), 120)"], cwd: process.cwd() }],
      },
    ];
    const started = Date.now();
    const res = await runTasks(tasks, { concurrency: 3 });
    const elapsed = Date.now() - started;
    assert.deepEqual(
      res.map((r) => [r.id, r.status]),
      [
        ["slow-pass", 0],
        ["fast-fail", 2],
        ["slow-pass-2", 0],
      ],
    );
    assert.match(res[0].stdout, /one/);
    assert.match(res[1].stderr, /boom/);
    assert.ok(elapsed < 230, `expected concurrent execution < 230ms, took ${elapsed}ms`);
  });
});
