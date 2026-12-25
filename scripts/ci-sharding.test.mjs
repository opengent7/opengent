import assert from "node:assert/strict";
import { chmodSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join, resolve } from "node:path";
import { spawnSync } from "node:child_process";
import test from "node:test";
import { fileURLToPath } from "node:url";

const repoRoot = resolve(dirname(fileURLToPath(import.meta.url)), "..");
const testShardScript = join(repoRoot, "scripts/ci/go-test-shard.sh");
const raceShardScript = join(repoRoot, "scripts/ci/go-race-shard.sh");

function makeFakeGo(dir, name, body) {
  const bin = join(dir, name);
  writeFileSync(bin, `#!/usr/bin/env bash\nset -euo pipefail\n${body}\n`, { mode: 0o755 });
  chmodSync(bin, 0o755);
  return bin;
}

function makeFailingSortDir(parentDir, name, exitCode) {
  const binDir = join(parentDir, name);
  const sortPath = join(binDir, "sort");
  spawnSync("mkdir", ["-p", binDir]);
  writeFileSync(sortPath, `#!/usr/bin/env bash\nexit ${exitCode}\n`, { mode: 0o755 });
  chmodSync(sortPath, 0o755);
  return binDir;
}

test("go-test-shard.sh partitions all packages, Test, Fuzz, and Example without drops or duplicates, handles true empty shards, and runs sdk/go once", () => {
  const work = mkdtempSync(join(tmpdir(), "og-ci-shard-test-"));
  try {
    const goLog = join(work, "go-invocations.log");
    const fakeGo = makeFakeGo(
      work,
      "fake-go-partition",
      `
echo "$*" >> ${JSON.stringify(goLog)}
if [ "$1" = "test" ] && [ "$2" = "-tags=integration" ] && [ "$3" = "-list" ]; then
  if [ "$5" = "./test" ]; then
    printf '%s\\n' TestAlpha TestAlphaSub FuzzParse ExampleUsage BenchmarkIgnored
    exit 0
  fi
  if [ "$5" = "./internal/service" ]; then
    printf '%s\\n' TestSvcUnit TestSvcIntegration FuzzSvc ExampleSvc BenchmarkSvc
    exit 0
  fi
fi
if [ "$1" = "list" ] && [ "$2" = "-tags=integration" ]; then
  printf '%s\\n' \\
    github.com/opengent7/opengent/server/test \\
    github.com/opengent7/opengent/server/internal/service \\
    github.com/opengent7/opengent/server/internal/store \\
    github.com/opengent7/opengent/server/internal/domain
  exit 0
fi
if [ "$1" = "test" ]; then
  # Real non-dry-run mode for empty-shard verification must never invoke go test with empty args
  exit 0
fi
echo "unexpected go invocation: $*" >&2
exit 99
`,
    );

    const pkgs = [];
    const svcs = [];
    const tsts = [];
    let sdkRuns = 0;
    const emptyShards = [];

    // 12 shards > 10 total items (4 server/test + 4 service + 2 pkgs) guarantees >= 2 true empty shards.
    for (let i = 0; i < 12; i++) {
      const res = spawnSync("bash", [testShardScript, "12", String(i)], {
        cwd: repoRoot,
        env: { ...process.env, GO_BIN: fakeGo, GO_SHARD_DRY_RUN: "1" },
        encoding: "utf8",
      });
      assert.equal(res.status, 0, `shard ${i} failed: ${res.stderr}`);
      let assigned = 0;
      for (const line of res.stdout.split(/\r?\n/)) {
        if (line.startsWith("PKG ")) {
          pkgs.push(line.slice(4));
          assigned++;
        } else if (line.startsWith("SVC ")) {
          svcs.push(line.slice(4));
          assigned++;
        } else if (line.startsWith("TST ")) {
          tsts.push(line.slice(4));
          assigned++;
        } else if (line === "SDK sdk/go") {
          sdkRuns++;
        }
      }
      if (assigned === 0 && i !== 0) {
        emptyShards.push(i);
      }
    }

    assert.ok(emptyShards.length >= 2, `expected >= 2 true empty shards, got ${emptyShards.length}`);
    assert.deepEqual(pkgs.sort(), [
      "github.com/opengent7/opengent/server/internal/domain",
      "github.com/opengent7/opengent/server/internal/store",
    ]);
    assert.deepEqual(svcs.sort(), ["ExampleSvc", "FuzzSvc", "TestSvcIntegration", "TestSvcUnit"]);
    assert.deepEqual(tsts.sort(), ["ExampleUsage", "FuzzParse", "TestAlpha", "TestAlphaSub"]);
    assert.equal(sdkRuns, 1, "sdk/go must run on exactly one shard");

    // Verify executing a true empty shard WITHOUT DRY_RUN exits 0 and never runs `go test` beyond `-list`.
    writeFileSync(goLog, "");
    const emptyRun = spawnSync("bash", [testShardScript, "12", String(emptyShards[0])], {
      cwd: repoRoot,
      env: { ...process.env, GO_BIN: fakeGo },
      encoding: "utf8",
    });
    assert.equal(emptyRun.status, 0, `empty shard execution failed: ${emptyRun.stderr}`);
    const invocations = readFileSync(goLog, "utf8").trim().split(/\r?\n/);
    const nonListTests = invocations.filter((line) => line.startsWith("test ") && !line.includes(" -list "));
    assert.deepEqual(nonListTests, [], `empty shard must not invoke go test: ${JSON.stringify(nonListTests)}`);
  } finally {
    rmSync(work, { recursive: true, force: true });
  }
});

test("go-test-shard.sh fails closed when go test -list, go list, or sort fails", () => {
  const work = mkdtempSync(join(tmpdir(), "og-ci-shard-fail-"));
  try {
    const failTestList = makeFakeGo(
      work,
      "fake-go-fail-test-list",
      `
if [ "$1" = "test" ] && [ "$5" = "./test" ]; then echo "compile error in ./test" >&2; exit 2; fi
if [ "$1" = "test" ] && [ "$5" = "./internal/service" ]; then echo TestOk; exit 0; fi
if [ "$1" = "list" ]; then echo github.com/opengent7/opengent/server/internal/domain; exit 0; fi
exit 99
`,
    );
    const r1 = spawnSync("bash", [testShardScript, "2", "0"], {
      cwd: repoRoot,
      env: { ...process.env, GO_BIN: failTestList, GO_SHARD_DRY_RUN: "1" },
      encoding: "utf8",
    });
    assert.equal(r1.status, 2, "must propagate ./test enumeration failure exit code");

    const failSvcList = makeFakeGo(
      work,
      "fake-go-fail-svc-list",
      `
if [ "$1" = "test" ] && [ "$5" = "./test" ]; then echo TestOk; exit 0; fi
if [ "$1" = "test" ] && [ "$5" = "./internal/service" ]; then echo "compile error in ./internal/service" >&2; exit 3; fi
if [ "$1" = "list" ]; then echo github.com/opengent7/opengent/server/internal/domain; exit 0; fi
exit 99
`,
    );
    const r2 = spawnSync("bash", [testShardScript, "2", "0"], {
      cwd: repoRoot,
      env: { ...process.env, GO_BIN: failSvcList, GO_SHARD_DRY_RUN: "1" },
      encoding: "utf8",
    });
    assert.equal(r2.status, 3, "must propagate ./internal/service enumeration failure exit code");

    const emptyList = makeFakeGo(
      work,
      "fake-go-empty-list",
      `
if [ "$1" = "test" ]; then exit 0; fi
if [ "$1" = "list" ]; then exit 0; fi
exit 99
`,
    );
    const r3 = spawnSync("bash", [testShardScript, "2", "0"], {
      cwd: repoRoot,
      env: { ...process.env, GO_BIN: emptyList, GO_SHARD_DRY_RUN: "1" },
      encoding: "utf8",
    });
    assert.equal(r3.status, 1, "must fail when go list returns empty");

    // Healthy fakeGo paired with failing sort (exit 17) must propagate exact exit code 17.
    const healthyGo = makeFakeGo(
      work,
      "fake-go-healthy-for-sort",
      `
if [ "$1" = "test" ] && [ "$5" = "./test" ]; then echo TestA; exit 0; fi
if [ "$1" = "test" ] && [ "$5" = "./internal/service" ]; then echo TestS; exit 0; fi
if [ "$1" = "list" ]; then echo github.com/opengent7/opengent/server/internal/domain; exit 0; fi
exit 99
`,
    );
    const sortDir = makeFailingSortDir(work, "fail-sort-dir", 17);
    const rSort = spawnSync("bash", [testShardScript, "2", "0"], {
      cwd: repoRoot,
      env: { ...process.env, GO_BIN: healthyGo, GO_SHARD_DRY_RUN: "1", PATH: `${sortDir}:${process.env.PATH}` },
      encoding: "utf8",
    });
    assert.equal(rSort.status, 17, `go-test-shard.sh must propagate sort exit code 17, got ${rSort.status} (${rSort.stderr})`);
  } finally {
    rmSync(work, { recursive: true, force: true });
  }
});

test("go-race-shard.sh uses go list -race, shards factoryctl + packages with zero duplicates, handles empty shards, and propagates exact failure codes", () => {
  const work = mkdtempSync(join(tmpdir(), "og-ci-race-shard-"));
  try {
    const goLog = join(work, "race-go-invocations.log");
    const healthyRaceGo = makeFakeGo(
      work,
      "fake-go-race-healthy",
      `
echo "$*" >> ${JSON.stringify(goLog)}
if [ "$1" = "list" ] && [ "$2" = "-race" ] && [ "$3" = "./..." ]; then
  printf '%s\\n' \\
    github.com/opengent7/opengent/server/internal/tools/factoryctl \\
    github.com/opengent7/opengent/server/internal/operator \\
    github.com/opengent7/opengent/server/internal/domain \\
    github.com/opengent7/opengent/server/internal/gateway
  exit 0
fi
if [ "$1" = "test" ] && [ "$2" = "-race" ] && [ "$3" = "-list" ] && [ "$5" = "./internal/tools/factoryctl" ]; then
  printf '%s\\n' TestRound21FinalRegressions TestLiveRepositoryFactorySpecValid FuzzFactory ExampleFactory BenchmarkIgnored
  exit 0
fi
if [ "$1" = "test" ]; then
  exit 0
fi
echo "expected go list -race ./... or factoryctl -list, got: $*" >&2
exit 99
`,
    );

    const seenPkgs = [];
    const seenFc = [];
    let sdkRuns = 0;
    const emptyShards = [];
    // 10 shards > 7 total items (3 pkgs + 4 factoryctl funcs) guarantees >= 3 true empty shards.
    for (let i = 0; i < 10; i++) {
      const res = spawnSync("bash", [raceShardScript, "10", String(i)], {
        cwd: repoRoot,
        env: { ...process.env, GO_BIN: healthyRaceGo, GO_SHARD_DRY_RUN: "1" },
        encoding: "utf8",
      });
      assert.equal(res.status, 0, `race shard ${i} failed: ${res.stderr}`);
      let assigned = 0;
      for (const line of res.stdout.split(/\r?\n/)) {
        if (line.startsWith("PKG ")) {
          seenPkgs.push(line.slice(4));
          assigned++;
        } else if (line.startsWith("FC ")) {
          seenFc.push(line.slice(3));
          assigned++;
        } else if (line === "SDK sdk/go") {
          sdkRuns++;
        }
      }
      if (assigned === 0 && i !== 0) {
        emptyShards.push(i);
      }
    }

    assert.ok(emptyShards.length >= 3, `expected >= 3 true empty race shards, got ${emptyShards.length}`);
    assert.deepEqual(seenPkgs.sort(), [
      "github.com/opengent7/opengent/server/internal/domain",
      "github.com/opengent7/opengent/server/internal/gateway",
      "github.com/opengent7/opengent/server/internal/operator",
    ]);
    assert.deepEqual(seenFc.sort(), [
      "ExampleFactory",
      "FuzzFactory",
      "TestLiveRepositoryFactorySpecValid",
      "TestRound21FinalRegressions",
    ]);
    assert.equal(sdkRuns, 1, "sdk/go race tests must run on shard 0 only");

    // Non-dry-run empty race shard must exit 0 without invoking go test (except -list).
    writeFileSync(goLog, "");
    const emptyRun = spawnSync("bash", [raceShardScript, "10", String(emptyShards[0])], {
      cwd: repoRoot,
      env: { ...process.env, GO_BIN: healthyRaceGo },
      encoding: "utf8",
    });
    assert.equal(emptyRun.status, 0, `empty race shard execution failed: ${emptyRun.stderr}`);
    const invocations = readFileSync(goLog, "utf8").trim().split(/\r?\n/);
    const nonListTests = invocations.filter((line) => line.startsWith("test ") && !line.includes(" -list "));
    assert.deepEqual(nonListTests, [], `empty race shard must not invoke go test: ${JSON.stringify(nonListTests)}`);

    // Separate binary for failing factoryctl -list (does NOT overwrite healthyRaceGo).
    const failFcList = makeFakeGo(
      work,
      "fake-go-race-fail-fc",
      `
if [ "$1" = "list" ] && [ "$2" = "-race" ]; then
  printf '%s\\n' github.com/opengent7/opengent/server/internal/tools/factoryctl github.com/opengent7/opengent/server/internal/domain
  exit 0
fi
if [ "$1" = "test" ] && [ "$5" = "./internal/tools/factoryctl" ]; then
  echo "compile fail" >&2
  exit 4
fi
exit 99
`,
    );
    const rFcFail = spawnSync("bash", [raceShardScript, "4", "0"], {
      cwd: repoRoot,
      env: { ...process.env, GO_BIN: failFcList, GO_SHARD_DRY_RUN: "1" },
      encoding: "utf8",
    });
    assert.equal(rFcFail.status, 4, "factoryctl enumeration failure must propagate exit code 4");

    // Healthy binary paired with failing sort (exit 17) must propagate exact exit code 17.
    const sortDir = makeFailingSortDir(work, "fail-race-sort-dir", 17);
    const rSortFail = spawnSync("bash", [raceShardScript, "4", "0"], {
      cwd: repoRoot,
      env: { ...process.env, GO_BIN: healthyRaceGo, GO_SHARD_DRY_RUN: "1", PATH: `${sortDir}:${process.env.PATH}` },
      encoding: "utf8",
    });
    assert.equal(rSortFail.status, 17, `go-race-shard.sh must propagate exact sort exit code 17, got ${rSortFail.status} (${rSortFail.stderr})`);
  } finally {
    rmSync(work, { recursive: true, force: true });
  }
});
