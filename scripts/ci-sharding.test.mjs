import assert from "node:assert/strict";
import { chmodSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join, resolve } from "node:path";
import { spawnSync } from "node:child_process";
import test from "node:test";
import { fileURLToPath } from "node:url";

const repoRoot = resolve(dirname(fileURLToPath(import.meta.url)), "..");
const testShardScript = join(repoRoot, "scripts/ci/go-test-shard.sh");
const raceShardScript = join(repoRoot, "scripts/ci/go-race-shard.sh");

function makeFakeGo(dir, body) {
  const bin = join(dir, "fake-go");
  writeFileSync(bin, `#!/usr/bin/env bash\nset -euo pipefail\n${body}\n`, { mode: 0o755 });
  chmodSync(bin, 0o755);
  return bin;
}

test("go-test-shard.sh partitions all packages, Test, Fuzz, and Example without drops or duplicates and runs sdk/go once", () => {
  const work = mkdtempSync(join(tmpdir(), "og-ci-shard-test-"));
  try {
    const fakeGo = makeFakeGo(
      work,
      `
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
echo "unexpected go invocation: $*" >&2
exit 99
`,
    );

    const pkgs = [];
    const svcs = [];
    const tsts = [];
    let sdkRuns = 0;

    // 6 shards > items ensures empty shards are also exercised cleanly.
    for (let i = 0; i < 6; i++) {
      const res = spawnSync("bash", [testShardScript, "6", String(i)], {
        cwd: repoRoot,
        env: { ...process.env, GO_BIN: fakeGo, GO_SHARD_DRY_RUN: "1" },
        encoding: "utf8",
      });
      assert.equal(res.status, 0, `shard ${i} failed: ${res.stderr}`);
      for (const line of res.stdout.split(/\r?\n/)) {
        if (line.startsWith("PKG ")) pkgs.push(line.slice(4));
        else if (line.startsWith("SVC ")) svcs.push(line.slice(4));
        else if (line.startsWith("TST ")) tsts.push(line.slice(4));
        else if (line === "SDK sdk/go") sdkRuns++;
      }
    }

    assert.deepEqual(pkgs.sort(), [
      "github.com/opengent7/opengent/server/internal/domain",
      "github.com/opengent7/opengent/server/internal/store",
    ]);
    assert.deepEqual(svcs.sort(), ["ExampleSvc", "FuzzSvc", "TestSvcIntegration", "TestSvcUnit"]);
    assert.deepEqual(tsts.sort(), ["ExampleUsage", "FuzzParse", "TestAlpha", "TestAlphaSub"]);
    assert.equal(sdkRuns, 1, "sdk/go must run on exactly one shard");
  } finally {
    rmSync(work, { recursive: true, force: true });
  }
});

test("go-test-shard.sh fails closed when go test -list, go list, or sort fails", () => {
  const work = mkdtempSync(join(tmpdir(), "og-ci-shard-fail-"));
  try {
    // 1) ./test enumeration failure must not be swallowed by later go list succeeding
    const failTestList = makeFakeGo(
      work,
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
    assert.notEqual(r1.status, 0, "must fail when ./test enumeration fails");

    // 2) ./internal/service enumeration failure must not be swallowed
    const failSvcList = makeFakeGo(
      work,
      `
if [ "$1" = "test" ] && [ "$5" = "./test" ]; then echo TestOk; exit 0; fi
if [ "$1" = "test" ] && [ "$5" = "./internal/service" ]; then echo "compile error in ./internal/service" >&2; exit 2; fi
if [ "$1" = "list" ]; then echo github.com/opengent7/opengent/server/internal/domain; exit 0; fi
exit 99
`,
    );
    const r2 = spawnSync("bash", [testShardScript, "2", "0"], {
      cwd: repoRoot,
      env: { ...process.env, GO_BIN: failSvcList, GO_SHARD_DRY_RUN: "1" },
      encoding: "utf8",
    });
    assert.notEqual(r2.status, 0, "must fail when ./internal/service enumeration fails");

    // 3) Empty go list must fail closed
    const emptyList = makeFakeGo(
      work,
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
    assert.notEqual(r3.status, 0, "must fail when go list returns empty");
  } finally {
    rmSync(work, { recursive: true, force: true });
  }
});

test("go-race-shard.sh uses go list -race, shards factoryctl functions + packages with zero duplicates, and fails closed on errors", () => {
  const work = mkdtempSync(join(tmpdir(), "og-ci-race-shard-"));
  try {
    const fakeGo = makeFakeGo(
      work,
      `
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
echo "expected go list -race ./... or factoryctl -list, got: $*" >&2
exit 99
`,
    );

    const seenPkgs = [];
    const seenFc = [];
    let sdkRuns = 0;
    for (let i = 0; i < 4; i++) {
      const res = spawnSync("bash", [raceShardScript, "4", String(i)], {
        cwd: repoRoot,
        env: { ...process.env, GO_BIN: fakeGo, GO_SHARD_DRY_RUN: "1" },
        encoding: "utf8",
      });
      assert.equal(res.status, 0, `race shard ${i} failed: ${res.stderr}`);
      for (const line of res.stdout.split(/\r?\n/)) {
        if (line.startsWith("PKG ")) seenPkgs.push(line.slice(4));
        else if (line.startsWith("FC ")) seenFc.push(line.slice(3));
        else if (line === "SDK sdk/go") sdkRuns++;
      }
    }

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

    // Failing factoryctl -list must fail closed.
    const failFcList = makeFakeGo(
      work,
      `
if [ "$1" = "list" ] && [ "$2" = "-race" ]; then
  printf '%s\\n' github.com/opengent7/opengent/server/internal/tools/factoryctl github.com/opengent7/opengent/server/internal/domain
  exit 0
fi
if [ "$1" = "test" ] && [ "$5" = "./internal/tools/factoryctl" ]; then
  echo "compile fail" >&2
  exit 2
fi
exit 99
`,
    );
    const rFcFail = spawnSync("bash", [raceShardScript, "4", "0"], {
      cwd: repoRoot,
      env: { ...process.env, GO_BIN: failFcList, GO_SHARD_DRY_RUN: "1" },
      encoding: "utf8",
    });
    assert.notEqual(rFcFail.status, 0, "factoryctl enumeration failure must fail the shard script");

    // Failing sort in PATH must cause script exit non-zero (no swallowed process substitution).
    const badBinDir = join(work, "bad-bin");
    const fakeSort = join(work, "sort");
    writeFileSync(fakeSort, "#!/usr/bin/env bash\nexit 17\n", { mode: 0o755 });
    chmodSync(fakeSort, 0o755);
    const rSortFail = spawnSync("bash", [raceShardScript, "4", "0"], {
      cwd: repoRoot,
      env: { ...process.env, GO_BIN: fakeGo, GO_SHARD_DRY_RUN: "1", PATH: `${work}:${badBinDir}:${process.env.PATH}` },
      encoding: "utf8",
    });
    assert.notEqual(rSortFail.status, 0, "sort failure must fail the shard script");
  } finally {
    rmSync(work, { recursive: true, force: true });
  }
});
