import assert from "node:assert/strict";
import { execFile, spawn } from "node:child_process";
import { chmodSync, existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import path from "node:path";
import { describe, test } from "node:test";
import { fileURLToPath } from "node:url";
import { promisify } from "node:util";

const execFileAsync = promisify(execFile);

import {
  buildGenTasks,
  buildLintTasks,
  buildSdkTasks,
  buildTestRaceTasks,
  buildTestTasks,
  commandExists,
  resolveConcurrency,
  runTasks,
  signalExitCode,
  splitCommandString,
} from "./run-parallel-tasks.mjs";

const repoRoot = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..");

describe("scripts-suite: run-parallel-tasks", { concurrency: true }, () => {
  test("splitCommandString handles quoted paths, empty quoted args, Bash double-quote escapes, and rejects invalid inputs", () => {
    assert.deepEqual(splitCommandString("go tool sqlc"), { cmd: "go", args: ["tool", "sqlc"] });
    assert.deepEqual(splitCommandString("'/opt/my tools/buf' --version"), {
      cmd: "/opt/my tools/buf",
      args: ["--version"],
    });
    assert.deepEqual(splitCommandString('"/opt/my tools/sqlc" "" \'\' --flag "a\\nb" "x\\"y\\\\z"'), {
      cmd: "/opt/my tools/sqlc",
      args: ["", "", "--flag", "a\\nb", 'x"y\\z'],
    });
    assert.deepEqual(splitCommandString("/opt/my\\ tools/sqlc generate"), {
      cmd: "/opt/my tools/sqlc",
      args: ["generate"],
    });
    assert.throws(() => splitCommandString(""));
    assert.throws(() => splitCommandString('""'));
    assert.throws(() => splitCommandString('go "unterminated'));
    assert.throws(() => splitCommandString("go trailing\\"));
  });

  test("resolveConcurrency honors SERIAL=1 and JOBS overrides", () => {
    assert.equal(resolveConcurrency({ SERIAL: "1", JOBS: "4" }), 1);
    assert.equal(resolveConcurrency({ JOBS: "3" }), 3);
    assert.throws(() => resolveConcurrency({ JOBS: "0" }), RangeError);
    assert.throws(() => resolveConcurrency({ JOBS: "abc" }), RangeError);
  });

  test("buildGenTasks declares mgdigest DAG dependencies on sqlc and proto, honors tool overrides, and skips unavailable pnpm/uv", () => {
    const full = buildGenTasks(
      "/repo",
      {
        OAPI_CODEGEN: '"/opt/my tools/oapi-codegen"',
        SQLC: '"/opt/my tools/sqlc"',
        BUF: "'/opt/my tools/buf'",
        CONTROLLER_GEN: "/bin/cgen",
      },
      { hasCommand: () => true },
    );
    assert.deepEqual(
      full.tasks.map((t) => t.id),
      [
        "openapi-server",
        "http-operations",
        "ogctl-catalog",
        "openapi-sdk-go",
        "sqlc",
        "proto",
        "mgdigest",
        "modelmetagen",
        "config-reference",
        "k8s-crd",
        "sdk-typescript",
        "sdk-python",
      ],
    );
    assert.deepEqual(full.tasks.find((t) => t.id === "ogctl-catalog").dependsOn, ["openapi-server"]);
    assert.deepEqual(full.tasks.find((t) => t.id === "mgdigest").dependsOn, ["sqlc", "proto"]);
    assert.equal(full.tasks.find((t) => t.id === "openapi-server").steps[1].cmd, "/opt/my tools/oapi-codegen");
    assert.equal(full.tasks.find((t) => t.id === "openapi-sdk-go").steps[0].cmd, "/opt/my tools/oapi-codegen");
    assert.equal(full.tasks.find((t) => t.id === "sqlc").steps[0].cmd, "/opt/my tools/sqlc");
    assert.equal(full.tasks.find((t) => t.id === "proto").steps[0].cmd, "/opt/my tools/buf");
    assert.equal(full.tasks.find((t) => t.id === "k8s-crd").steps[0].cmd, "/bin/cgen");
    assert.deepEqual(full.skippedMessages, []);

    const noOptional = buildGenTasks("/repo", {}, { hasCommand: () => false });
    assert.equal(noOptional.tasks.some((t) => t.id === "sdk-typescript" || t.id === "sdk-python"), false);
    assert.equal(noOptional.skippedMessages.length, 2);
  });

  test("buildLintTasks forwards FACTORY_ARGS identically to factory-check and deduplicates admin-web comment scanning", () => {
    const baseOpts = {
      hasCommand: (c) => c === "pnpm" || c === "actionlint",
      pathExists: () => true,
      listDir: () => ["ci.yml", "README.md"],
    };

    const noFactoryArgs = buildLintTasks("/repo", {}, baseOpts);
    assert.deepEqual(noFactoryArgs.tasks.find((t) => t.id === "factory-check").steps[0].args, [
      "run",
      "./internal/tools/factoryctl",
      "check",
      "--repo",
      "..",
    ]);
    assert.deepEqual(noFactoryArgs.tasks.find((t) => t.id === "check-comments").steps[0].args, [
      "scripts/check-comments.mjs",
      "sdk/typescript",
      "sdk/python",
    ]);

    const emptyFactoryArgs = buildLintTasks("/repo", { FACTORY_ARGS: "" }, baseOpts);
    assert.deepEqual(emptyFactoryArgs.tasks.find((t) => t.id === "factory-check").steps[0].args, [
      "run",
      "./internal/tools/factoryctl",
      "check",
      "--repo",
      "..",
      "--args-from-env",
      "FACTORY_ARGS",
    ]);

    const quotedFactoryArgs = buildLintTasks(
      "/repo",
      { FACTORYCTL: '"/opt/my tools/factoryctl"', FACTORY_ARGS: '--entry "ci check"' },
      baseOpts,
    );
    const fcStep = quotedFactoryArgs.tasks.find((t) => t.id === "factory-check").steps[0];
    assert.equal(fcStep.cmd, "/opt/my tools/factoryctl");
    assert.deepEqual(fcStep.args, ["check", "--repo", "..", "--args-from-env", "FACTORY_ARGS"]);

    const withoutPnpm = buildLintTasks("/repo", {}, {
      hasCommand: () => false,
      pathExists: () => true,
      listDir: () => [],
    });
    assert.deepEqual(withoutPnpm.tasks.find((t) => t.id === "check-comments").steps[0].args, [
      "scripts/check-comments.mjs",
      "admin-web",
      "sdk/typescript",
      "sdk/python",
    ]);
    assert.equal(withoutPnpm.tasks.some((t) => t.id === "admin-web-lint"), false);
  });

  test("runTasks proves concurrent execution via rendezvous barrier and preserves deterministic order", async () => {
    const dir = mkdtempSync(path.join(tmpdir(), "og-parallel-barrier-"));
    try {
      const aReady = path.join(dir, "a.ready");
      const bReady = path.join(dir, "b.ready");
      const barrierScript = [
        'const fs = require("node:fs");',
        'const [mine, peer, label] = process.argv.slice(1);',
        'fs.writeFileSync(mine, "1");',
        "const deadline = Date.now() + 5000;",
        "const tick = () => {",
        "  if (fs.existsSync(peer)) { console.log(label); return; }",
        '  if (Date.now() > deadline) { console.error("barrier timeout"); process.exit(1); }',
        "  setTimeout(tick, 15);",
        "};",
        "tick();",
      ].join("\n");
      const tasks = [
        {
          id: "worker-a",
          steps: [{ cmd: process.execPath, args: ["-e", barrierScript, aReady, bReady, "one"], cwd: dir }],
        },
        {
          id: "fast-fail",
          steps: [{ cmd: process.execPath, args: ["-e", "console.error('boom'); process.exit(2)"], cwd: dir }],
        },
        {
          id: "worker-b",
          steps: [{ cmd: process.execPath, args: ["-e", barrierScript, bReady, aReady, "three"], cwd: dir }],
        },
      ];
      const res = await runTasks(tasks, { concurrency: 3 });
      assert.deepEqual(
        res.map((r) => [r.id, r.status]),
        [
          ["worker-a", 0],
          ["fast-fail", 2],
          ["worker-b", 0],
        ],
      );
      assert.match(res[0].stdout, /one/);
      assert.match(res[1].stderr, /boom/);
      assert.match(res[2].stdout, /three/);
    } finally {
      rmSync(dir, { recursive: true, force: true });
    }
  });

  test("runTasks enforces DAG ordering, skips dependents on upstream failure, and rejects unknown or cyclic dependencies", async () => {
    const dir = mkdtempSync(path.join(tmpdir(), "og-parallel-dag-"));
    try {
      const orderFile = path.join(dir, "order.log");
      const appendScript = 'require("node:fs").appendFileSync(process.argv[1], process.argv[2] + "\\n");';
      const delayedAppendScript =
        'setTimeout(() => { require("node:fs").appendFileSync(process.argv[1], process.argv[2] + "\\n"); }, 40);';

      const okTasks = [
        {
          id: "downstream",
          dependsOn: ["dep-a", "dep-b"],
          steps: [{ cmd: process.execPath, args: ["-e", appendScript, orderFile, "downstream"], cwd: dir }],
        },
        {
          id: "dep-a",
          steps: [{ cmd: process.execPath, args: ["-e", delayedAppendScript, orderFile, "dep-a"], cwd: dir }],
        },
        {
          id: "dep-b",
          steps: [{ cmd: process.execPath, args: ["-e", delayedAppendScript, orderFile, "dep-b"], cwd: dir }],
        },
      ];
      const okRes = await runTasks(okTasks, { concurrency: 3 });
      assert.deepEqual(
        okRes.map((r) => [r.id, r.status]),
        [
          ["downstream", 0],
          ["dep-a", 0],
          ["dep-b", 0],
        ],
      );
      const lines = readFileSync(orderFile, "utf8").trim().split("\n");
      assert.equal(lines.length, 3);
      assert.equal(lines[2], "downstream", `downstream must run after both deps, got ${JSON.stringify(lines)}`);

      const ranFlag = path.join(dir, "must-not-run");
      const writeFlagScript = 'require("node:fs").writeFileSync(process.argv[1], "1");';
      const failTasks = [
        {
          id: "upstream-fail",
          steps: [{ cmd: process.execPath, args: ["-e", "process.exit(3)"], cwd: dir }],
        },
        {
          id: "upstream-ok",
          steps: [{ cmd: process.execPath, args: ["-e", "process.exit(0)"], cwd: dir }],
        },
        {
          id: "dependent",
          dependsOn: ["upstream-fail", "upstream-ok"],
          steps: [{ cmd: process.execPath, args: ["-e", writeFlagScript, ranFlag], cwd: dir }],
        },
      ];
      const failRes = await runTasks(failTasks, { concurrency: 3 });
      assert.equal(failRes[0].status, 3);
      assert.equal(failRes[1].status, 0);
      assert.equal(failRes[2].status, 1);
      assert.equal(failRes[2].skipped, true);
      assert.match(failRes[2].stderr, /skipped because dependency upstream-fail failed/);
      assert.equal(existsSync(ranFlag), false, "dependent task must not start after upstream failure");

      await assert.rejects(
        () => runTasks([{ id: "a", dependsOn: ["missing"], steps: [] }], { concurrency: 1 }),
        /unknown task missing/,
      );
      await assert.rejects(
        () =>
          runTasks(
            [
              { id: "a", dependsOn: ["b"], steps: [] },
              { id: "b", dependsOn: ["a"], steps: [] },
            ],
            { concurrency: 1 },
          ),
        /cyclic task dependency/,
      );
    } finally {
      rmSync(dir, { recursive: true, force: true });
    }
  });

  test("runTasks cancels queued tasks and cleans up grandchild process trees on SIGINT and SIGTERM", async () => {
    const dir = mkdtempSync(path.join(tmpdir(), "og-parallel-sig-"));
    try {
      const readValidPid = (filePath) => {
        if (!existsSync(filePath)) return null;
        const raw = readFileSync(filePath, "utf8").trim();
        if (!/^[1-9][0-9]*$/.test(raw)) return null;
        const pid = Number(raw);
        return Number.isSafeInteger(pid) && pid > 1 ? pid : null;
      };

      const driver = path.join(dir, "driver.mjs");
      writeFileSync(
        driver,
        [
          'import { pathToFileURL } from "node:url";',
          "const [modulePath, workDir, pidFile, queuedMarker] = process.argv.slice(2);",
          "const { runTasks, signalExitCode } = await import(pathToFileURL(modulePath).href);",
          'const writeMarkerScript = "require(\\"node:fs\\").writeFileSync(process.argv[1], process.argv[2]);";',
          "const tasks = [",
          "  {",
          '    id: "first",',
          "    steps: [",
          "      {",
          '        cmd: "bash",',
          '        args: ["-c", "sleep 30 & printf \'%s\\\\n\' \\"$!\\" > \\"$1.tmp\\" && mv \\"$1.tmp\\" \\"$1\\" && wait", "_", pidFile],',
          "        cwd: workDir,",
          "      },",
          "      {",
          "        cmd: process.execPath,",
          '        args: ["-e", writeMarkerScript, queuedMarker, "step2"],',
          "        cwd: workDir,",
          "      },",
          "    ],",
          "  },",
          "  {",
          '    id: "queued",',
          "    steps: [",
          "      {",
          "        cmd: process.execPath,",
          '        args: ["-e", writeMarkerScript, queuedMarker, "queued"],',
          "        cwd: workDir,",
          "      },",
          "    ],",
          "  },",
          "];",
          "const res = await runTasks(tasks, { concurrency: 1, killGraceMs: 300 });",
          "process.exitCode = res.cancelledSignal ? signalExitCode(res.cancelledSignal) : 0;",
        ].join("\n"),
      );

      const runnerModulePath = path.join(repoRoot, "scripts/run-parallel-tasks.mjs");
      for (const sig of ["SIGINT", "SIGTERM"]) {
        const pidFile = path.join(dir, `grandchild-${sig}.pid`);
        const queuedMarker = path.join(dir, `queued-${sig}.ran`);

        const child = spawn(process.execPath, [driver, runnerModulePath, dir, pidFile, queuedMarker], {
          cwd: dir,
          stdio: ["ignore", "pipe", "pipe"],
        });
        let childStderr = "";
        child.stderr.setEncoding("utf8");
        child.stderr.on("data", (d) => {
          childStderr += d;
        });
        let grandPid = null;
        try {
          const waitDeadline = Date.now() + 5000;
          while (Date.now() < waitDeadline) {
            grandPid = readValidPid(pidFile);
            if (grandPid !== null) break;
            await new Promise((r) => setTimeout(r, 30));
          }
          assert.ok(grandPid !== null, `${sig}: grandchild pid file not written (stderr=${childStderr})`);
          child.kill(sig);
          const closed = await new Promise((resolve) => {
            const timer = setTimeout(() => resolve({ timedOut: true, code: null, signal: null }), 5000);
            child.once("close", (code, signal) => {
              clearTimeout(timer);
              resolve({ timedOut: false, code, signal });
            });
          });
          assert.equal(closed.timedOut, false, `${sig}: runner did not exit within 5s`);
          assert.equal(
            closed.code,
            signalExitCode(sig),
            `${sig}: expected exit code ${signalExitCode(sig)}, got code=${closed.code} signal=${closed.signal}`,
          );
          await new Promise((r) => setTimeout(r, 80));
          let alive = true;
          try {
            process.kill(grandPid, 0);
          } catch {
            alive = false;
          }
          assert.equal(alive, false, `${sig}: grandchild pid ${grandPid} survived signal`);
          assert.equal(existsSync(queuedMarker), false, `${sig}: queued task or step 2 must not start after signal`);
        } finally {
          if (child.exitCode === null && child.signalCode === null) {
            try {
              child.kill("SIGKILL");
            } catch {
              // ignore
            }
          }
          const finalPid = grandPid ?? readValidPid(pidFile);
          if (finalPid !== null) {
            try {
              process.kill(finalPid, "SIGKILL");
            } catch {
              // ignore
            }
          }
        }
      }
    } finally {
      rmSync(dir, { recursive: true, force: true });
    }
  });

  test("Makefile gen and lint preserve quoted tool overrides, FACTORY_ARGS forwarding, and no-Node serial fallback", async () => {
    const { stdout: genOut } = await execFileAsync(
      "make",
      [
        "gen",
        "DRY_RUN=1",
        'SQLC="/opt/my tools/sqlc"',
        "BUF='/opt/my tools/buf'",
        'CONTROLLER_GEN="/opt/my tools/cgen"',
      ],
      { cwd: repoRoot, encoding: "utf8" },
    );
    assert.match(genOut, /\[dry-run\] http-operations: go run \.\/internal\/tools\/httpopsgen api\/openapi\.yaml internal\/http\/operations_gen\.go/);
    assert.match(genOut, /\[dry-run\] sqlc: \/opt\/my tools\/sqlc generate/);
    assert.match(genOut, /\[dry-run\] proto: \/opt\/my tools\/buf lint && \/opt\/my tools\/buf generate/);
    assert.match(genOut, /\[dry-run\] mgdigest \(after: sqlc, proto\):/);
    assert.match(genOut, /\[dry-run\] k8s-crd: \/opt\/my tools\/cgen object/);

    const { stdout: lintWithArgsOut } = await execFileAsync(
      "make",
      ["lint", "DRY_RUN=1", 'FACTORYCTL="/opt/my tools/factoryctl"', 'FACTORY_ARGS=--invalid "two words"'],
      { cwd: repoRoot, encoding: "utf8" },
    );
    assert.match(
      lintWithArgsOut,
      /\[dry-run\] factory-check: \/opt\/my tools\/factoryctl check --repo \.\. --args-from-env FACTORY_ARGS/,
    );

    const { stdout: lintNoArgsOut } = await execFileAsync("make", ["lint", "DRY_RUN=1"], {
      cwd: repoRoot,
      encoding: "utf8",
      env: Object.fromEntries(Object.entries(process.env).filter(([k]) => k !== "FACTORY_ARGS")),
    });
    assert.doesNotMatch(lintNoArgsOut, /--args-from-env FACTORY_ARGS/);

    // Verify Makefile falls back cleanly to original serial recipes when node is absent from PATH.
    const noNodeBin = mkdtempSync(path.join(tmpdir(), "og-no-node-bin-"));
    try {
      const linkTool = async (name) => {
        try {
          const { stdout } = await execFileAsync("which", [name], { encoding: "utf8" });
          const resolved = stdout.trim();
          if (resolved) {
            const { symlinkSync } = await import("node:fs");
            symlinkSync(resolved, path.join(noNodeBin, name));
          }
        } catch {
          // optional tool absent
        }
      };
      for (const tool of ["make", "bash", "sh", "git", "awk", "head", "sed", "tr"]) {
        await linkTool(tool);
      }
      const minimalEnv = { ...process.env, PATH: noNodeBin };
      const { stdout: genNoNodeOut } = await execFileAsync("make", ["-n", "gen"], {
        cwd: repoRoot,
        encoding: "utf8",
        env: minimalEnv,
      });
      assert.doesNotMatch(genNoNodeOut, /run-parallel-tasks\.mjs/);
      assert.match(genNoNodeOut, /go run \.\/internal\/tools\/httpopsgen api\/openapi\.yaml internal\/http\/operations_gen\.go/);
      assert.match(genNoNodeOut, /go tool sqlc generate/);
      assert.match(genNoNodeOut, /go run \.\/internal\/tools\/mgdigest/);
      const sqlcIdx = genNoNodeOut.indexOf("sqlc generate");
      const protoIdx = genNoNodeOut.indexOf("buf generate");
      const mgdigestIdx = genNoNodeOut.indexOf("mgdigest");
      assert.ok(sqlcIdx !== -1 && protoIdx !== -1 && mgdigestIdx !== -1);
      assert.ok(sqlcIdx < mgdigestIdx && protoIdx < mgdigestIdx, "fallback gen must run sqlc and proto before mgdigest");

      const { stdout: lintNoNodeOut } = await execFileAsync("make", ["-n", "lint"], {
        cwd: repoRoot,
        encoding: "utf8",
        env: minimalEnv,
      });
      assert.doesNotMatch(lintNoNodeOut, /run-parallel-tasks\.mjs/);
      assert.match(lintNoNodeOut, /golangci-lint run/);
      assert.match(lintNoNodeOut, /factory-check/);

      const { stdout: testNoNodeOut } = await execFileAsync("make", ["-n", "test"], {
        cwd: repoRoot,
        encoding: "utf8",
        env: minimalEnv,
      });
      assert.doesNotMatch(testNoNodeOut, /run-parallel-tasks\.mjs/);
      assert.match(testNoNodeOut, /go test \.\/\.\.\./);

      const { stdout: raceNoNodeOut } = await execFileAsync("make", ["-n", "test-race"], {
        cwd: repoRoot,
        encoding: "utf8",
        env: minimalEnv,
      });
      assert.doesNotMatch(raceNoNodeOut, /run-parallel-tasks\.mjs/);
      assert.match(raceNoNodeOut, /go test -race -timeout 25m \.\/\.\.\./);

      const { stdout: sdkNoNodeOut } = await execFileAsync("make", ["-n", "sdk"], {
        cwd: repoRoot,
        encoding: "utf8",
        env: minimalEnv,
      });
      assert.doesNotMatch(sdkNoNodeOut, /run-parallel-tasks\.mjs/);
      assert.match(sdkNoNodeOut, /sdk-go/);
      assert.match(sdkNoNodeOut, /sdk-python/);
    } finally {
      rmSync(noNodeBin, { recursive: true, force: true });
    }
  });

  test("buildTestTasks, buildTestRaceTasks, and buildSdkTasks declare exact task DAGs and Makefile DRY_RUN=1 matches", async () => {
    const fullTest = buildTestTasks("/repo", {}, { hasCommand: () => true });
    assert.deepEqual(
      fullTest.tasks.map((t) => t.id),
      ["server-go-test", "sdk-go-test", "sdk-python-test", "admin-web-test", "dependency-security"],
    );
    assert.deepEqual(fullTest.skippedMessages, []);

    const minimalTest = buildTestTasks("/repo", {}, { hasCommand: () => false });
    assert.deepEqual(
      minimalTest.tasks.map((t) => t.id),
      ["server-go-test", "sdk-go-test"],
    );
    assert.equal(minimalTest.skippedMessages.length, 2);

    const raceTasks = buildTestRaceTasks("/repo", { TEST_RACE_TIMEOUT: "15m" });
    assert.deepEqual(
      raceTasks.tasks.map((t) => t.id),
      ["server-go-test-race", "sdk-go-test-race"],
    );
    assert.deepEqual(raceTasks.tasks[0].steps[0].args, ["test", "-race", "-timeout", "15m", "./..."]);

    const sdkTasks = buildSdkTasks("/repo");
    assert.deepEqual(
      sdkTasks.tasks.map((t) => t.id),
      [
        "sdk-go",
        "sdk-python",
        "sdk-typescript-prepare",
        "sdk-typescript-typecheck",
        "sdk-typescript-lint",
        "sdk-typescript-test",
        "sdk-typescript-build",
      ],
    );
    for (const id of ["sdk-typescript-typecheck", "sdk-typescript-lint", "sdk-typescript-test", "sdk-typescript-build"]) {
      assert.deepEqual(sdkTasks.tasks.find((t) => t.id === id).dependsOn, ["sdk-typescript-prepare"]);
    }

    const [{ stdout: testDry }, { stdout: raceDry }, { stdout: sdkDry }] = await Promise.all([
      execFileAsync("make", ["test", "DRY_RUN=1"], { cwd: repoRoot, encoding: "utf8" }),
      execFileAsync("make", ["test-race", "DRY_RUN=1", "TEST_RACE_TIMEOUT=30m"], { cwd: repoRoot, encoding: "utf8" }),
      execFileAsync("make", ["sdk", "DRY_RUN=1"], { cwd: repoRoot, encoding: "utf8" }),
    ]);
    assert.match(testDry, /\[dry-run\] server-go-test: go test \.\/\.\.\./);
    assert.match(testDry, /\[dry-run\] sdk-go-test: go test \.\/\.\.\./);
    assert.match(raceDry, /\[dry-run\] server-go-test-race: go test -race -timeout 30m \.\/\.\.\./);
    assert.match(raceDry, /\[dry-run\] sdk-go-test-race: go test -race \.\/\.\.\./);
    assert.match(sdkDry, /\[dry-run\] sdk-typescript-build \(after: sdk-typescript-prepare\):/);
  });

  test("commandExists resolves tools via pure-Node PATH lookup even when external `which` is absent from PATH", () => {
    const isolatedBin = mkdtempSync(path.join(tmpdir(), "og-isolated-path-"));
    try {
      const uvPath = path.join(isolatedBin, "uv");
      const pnpmPath = path.join(isolatedBin, "pnpm");
      const nonExecPath = path.join(isolatedBin, "nonexec");
      const dirAsCmd = path.join(isolatedBin, "actionlint");

      writeFileSync(uvPath, "#!/usr/bin/env sh\nexit 0\n");
      chmodSync(uvPath, 0o755);
      writeFileSync(pnpmPath, "#!/usr/bin/env sh\nexit 0\n");
      chmodSync(pnpmPath, 0o755);
      writeFileSync(nonExecPath, "#!/usr/bin/env sh\nexit 0\n");
      chmodSync(nonExecPath, 0o644);
      mkdirSync(dirAsCmd);

      // Minimal PATH containing only our stub directory (no /usr/bin/which anywhere).
      const isolatedEnv = { PATH: `:${isolatedBin}:` };

      assert.equal(commandExists("uv", isolatedEnv), true);
      assert.equal(commandExists("pnpm", isolatedEnv), true);
      assert.equal(commandExists(uvPath, isolatedEnv), true);
      assert.equal(commandExists("which", isolatedEnv), false);
      assert.equal(commandExists("nonexec", isolatedEnv), false, "non-executable file must not match");
      assert.equal(commandExists("actionlint", isolatedEnv), false, "directory must not match");
      assert.equal(commandExists("missing-tool", isolatedEnv), false);
      assert.equal(commandExists("", isolatedEnv), false);
      assert.equal(commandExists("uv", { PATH: "" }), false);

      // Verify task builders actually schedule uv & pnpm tasks under this minimal PATH without `which`.
      const genRes = buildGenTasks("/repo", isolatedEnv);
      assert.equal(genRes.tasks.some((t) => t.id === "sdk-typescript"), true);
      assert.equal(genRes.tasks.some((t) => t.id === "sdk-python"), true);
      assert.deepEqual(genRes.skippedMessages, []);

      const testRes = buildTestTasks("/repo", isolatedEnv);
      assert.equal(testRes.tasks.some((t) => t.id === "sdk-python-test"), true);
      assert.equal(testRes.tasks.some((t) => t.id === "admin-web-test"), true);
      assert.equal(testRes.tasks.some((t) => t.id === "dependency-security"), true);

      const lintRes = buildLintTasks("/repo", isolatedEnv, {
        pathExists: () => true,
        listDir: () => ["ci.yml"],
      });
      assert.equal(lintRes.tasks.some((t) => t.id === "admin-web-lint"), true);
      assert.equal(lintRes.tasks.some((t) => t.id === "actionlint"), false);
    } finally {
      rmSync(isolatedBin, { recursive: true, force: true });
    }
  });
});
