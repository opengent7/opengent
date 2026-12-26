import assert from "node:assert/strict";
import { chmodSync, mkdirSync, mkdtempSync, readdirSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join, resolve } from "node:path";
import { spawnSync } from "node:child_process";
import test from "node:test";
import { fileURLToPath } from "node:url";

import { extractGoTestFunctions, listTestsFromFiles, listTestsFromPackageMeta } from "./ci/list-go-tests.mjs";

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
  mkdirSync(binDir, { recursive: true });
  const sortPath = join(binDir, "sort");
  writeFileSync(sortPath, `#!/usr/bin/env bash\nexit ${exitCode}\n`, { mode: 0o755 });
  chmodSync(sortPath, 0o755);
  return binDir;
}

test("list-go-tests.mjs matches Go test/fuzz/example discovery rules across syntax boundaries and fails closed on malformed input", () => {
  const standardSrc = `
package sample_test

import (
	"fmt"
	"testing"
)

func TestMain(m *testing.M) {}
func Test(t *testing.T) {}
func TestAlpha(t *testing.T) {}
func Test_underscore(*testing.T) {}
func Test123(_ *testing.T) {}
func Test中文(t *testing.T) {}
func TestMultiline(
	t *testing.T,
) {}

// Excluded Test* lookalikes
func Testlowercase(t *testing.T) {}
func TestHelper(t *testing.T, extra int) {}
func TestReturns(t *testing.T) bool { return true }
func TestGeneric[T any](t *testing.T) {}
type holder struct{}
func (h *holder) TestMethod(t *testing.T) {}

// Ignored strings and comments
var rawFake = \`
func TestInsideRawString(t *testing.T) {}
\`
/*
func TestInsideBlockComment(t *testing.T) {}
*/
// func TestInsideLineComment(t *testing.T) {}

func structReturnHelper() struct{ A int } {
	return struct{ A int }{A: 1}
}
func TestAfterStructReturn(t *testing.T) {}

// Fuzz
func Fuzz(f *testing.F) {}
func FuzzParse(f *testing.F) {}
func Fuzzlowercase(f *testing.F) {}
func FuzzWrongParam(f *testing.T) {}

// Benchmarks are ignored
func BenchmarkHotPath(b *testing.B) {}

// Examples
func Example() {
	fmt.Println("ok")
	// Output: ok
}
func ExampleUnordered() {
	fmt.Println("a")
	// Unordered output:
	// a
}
func ExampleEmptyOutput() {
	// Output:
}
func ExampleNoOutput() {
	_ = "// Output: fake inside string"
}
func Examplelowercase() {
	// Output: nope
}
`;

  assert.deepEqual(extractGoTestFunctions(standardSrc, "standard_test.go"), [
    "Test",
    "TestAlpha",
    "Test_underscore",
    "Test123",
    "Test中文",
    "TestMultiline",
    "TestAfterStructReturn",
    "Fuzz",
    "FuzzParse",
    "Example",
    "ExampleUnordered",
    "ExampleEmptyOutput",
  ]);

  const aliasSrc = `
package alias_test
import mytest "testing"
import "example.com/fake/testing"
func TestAliased(t *mytest.T) {}
func TestFakePkg(t *testing.T) {}
func FuzzAliased(f *mytest.F) {}
`;
  assert.deepEqual(extractGoTestFunctions(aliasSrc, "alias_test.go"), ["TestAliased", "FuzzAliased"]);

  const dotSrc = `
package dot_test
import . "testing"
func TestDotNamed(t *T) {}
func TestDotUnnamed(*T) {}
func FuzzDot(f *F) {}
`;
  assert.deepEqual(extractGoTestFunctions(dotSrc, "dot_test.go"), ["TestDotNamed", "TestDotUnnamed", "FuzzDot"]);

  const blankSrc = `
package blank_test
import _ "testing"
func TestBlank(t *testing.T) {}
`;
  assert.deepEqual(extractGoTestFunctions(blankSrc, "blank_test.go"), []);

  // Fail closed on syntax errors
  assert.throws(() => extractGoTestFunctions("package x\nvar s = `unterminated", "bad1.go"), /unterminated raw string/);
  assert.throws(() => extractGoTestFunctions("package x\n/* unterminated", "bad2.go"), /unterminated block comment/);
  assert.throws(() => extractGoTestFunctions("package x\nfunc TestX(t *testing.T) {", "bad3.go"), /unterminated function body/);
  assert.throws(() => extractGoTestFunctions('package x\nvar s = "bad\\\n"', "bad4.go"), /invalid escape/);
});

test("list-go-tests.mjs parses all real repository test files in sharded packages without error and excludes TestMain", () => {
  const dirs = [
    join(repoRoot, "server/test"),
    join(repoRoot, "server/internal/service"),
    join(repoRoot, "server/internal/tools/factoryctl"),
  ];
  for (const dir of dirs) {
    const files = readdirSync(dir)
      .filter((f) => f.endsWith("_test.go"))
      .map((f) => join(dir, f));
    assert.ok(files.length > 0, `expected *_test.go files in ${dir}`);
    const funcs = listTestsFromFiles(files);
    assert.ok(funcs.length > 0, `expected discovered tests in ${dir}`);
    assert.ok(!funcs.includes("TestMain"), `TestMain must never be listed in ${dir}`);
  }
});

test("go-test-shard.sh uses zero-compile go list, partitions all packages/Test/Fuzz/Example without drops or duplicates, handles true empty shards, and runs sdk/go once", () => {
  const work = mkdtempSync(join(tmpdir(), "og-ci-shard-test-"));
  try {
    const testDir = join(work, "pkg-test");
    const svcDir = join(work, "pkg-svc");
    mkdirSync(testDir, { recursive: true });
    mkdirSync(svcDir, { recursive: true });

    writeFileSync(
      join(testDir, "alpha_test.go"),
      `package test
import "testing"
func TestMain(m *testing.M) {}
func TestAlpha(t *testing.T) {}
func TestAlphaSub(t *testing.T) {}
func FuzzParse(f *testing.F) {}
func BenchmarkIgnored(b *testing.B) {}
`,
    );
    writeFileSync(
      join(testDir, "example_x_test.go"),
      `package test_test
func ExampleUsage() {
	// Output: ok
}
func ExampleSkippedWithoutOutput() {}
`,
    );
    writeFileSync(
      join(svcDir, "svc_test.go"),
      `package service
import "testing"
func TestSvcUnit(t *testing.T) {}
func TestSvcIntegration(t *testing.T) {}
func FuzzSvc(f *testing.F) {}
func ExampleSvc() {
	// Output: svc
}
func BenchmarkSvc(b *testing.B) {}
`,
    );

    const goLog = join(work, "go-invocations.log");
    const fakeGo = makeFakeGo(
      work,
      "fake-go-partition",
      `
echo "$*" >> ${JSON.stringify(goLog)}
if [ "$1" = "list" ] && [ "$2" = "-tags=integration" ] && [ "$3" = "-f" ]; then
  printf 'github.com/opengent7/opengent/server/test\\t%s\\talpha_test.go\\texample_x_test.go\\n' ${JSON.stringify(testDir)}
  printf 'github.com/opengent7/opengent/server/internal/service\\t%s\\tsvc_test.go\\t\\n' ${JSON.stringify(svcDir)}
  printf 'github.com/opengent7/opengent/server/internal/store\\t/tmp/store\\t\\t\\n'
  printf 'github.com/opengent7/opengent/server/internal/domain\\t/tmp/domain\\t\\t\\n'
  exit 0
fi
if [ "$1" = "test" ]; then
  if [[ "$*" == *" -list "* ]]; then
    echo "unexpected compile-heavy go test -list invocation: $*" >&2
    exit 98
  fi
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

    // Verify executing a true empty shard WITHOUT DRY_RUN exits 0 and NEVER invokes `go test` at all.
    writeFileSync(goLog, "");
    const emptyRun = spawnSync("bash", [testShardScript, "12", String(emptyShards[0])], {
      cwd: repoRoot,
      env: { ...process.env, GO_BIN: fakeGo },
      encoding: "utf8",
    });
    assert.equal(emptyRun.status, 0, `empty shard execution failed: ${emptyRun.stderr}`);
    const invocations = readFileSync(goLog, "utf8").trim().split(/\r?\n/);
    const testCalls = invocations.filter((line) => line.startsWith("test "));
    assert.deepEqual(testCalls, [], `empty shard must not invoke go test: ${JSON.stringify(testCalls)}`);
    assert.equal(invocations.length, 1, `expected single go list call on empty shard, got: ${JSON.stringify(invocations)}`);
  } finally {
    rmSync(work, { recursive: true, force: true });
  }
});

test("go-test-shard.sh fails closed when go list, test file parsing, missing package, or sort fails", () => {
  const work = mkdtempSync(join(tmpdir(), "og-ci-shard-fail-"));
  try {
    const failGoList = makeFakeGo(
      work,
      "fake-go-fail-list",
      `
if [ "$1" = "list" ]; then echo "broken import in ./test" >&2; exit 2; fi
exit 99
`,
    );
    const r1 = spawnSync("bash", [testShardScript, "2", "0"], {
      cwd: repoRoot,
      env: { ...process.env, GO_BIN: failGoList, GO_SHARD_DRY_RUN: "1" },
      encoding: "utf8",
    });
    assert.equal(r1.status, 2, "must propagate go list failure exit code");

    const emptyList = makeFakeGo(
      work,
      "fake-go-empty-list",
      `
if [ "$1" = "list" ]; then exit 0; fi
exit 99
`,
    );
    const r2 = spawnSync("bash", [testShardScript, "2", "0"], {
      cwd: repoRoot,
      env: { ...process.env, GO_BIN: emptyList, GO_SHARD_DRY_RUN: "1" },
      encoding: "utf8",
    });
    assert.equal(r2.status, 1, "must fail when go list returns empty");

    // Missing server/test package in metadata must fail closed
    const missingPkg = makeFakeGo(
      work,
      "fake-go-missing-pkg",
      `
if [ "$1" = "list" ]; then
  printf 'github.com/opengent7/opengent/server/internal/domain\\t/tmp/domain\\t\\t\\n'
  exit 0
fi
exit 99
`,
    );
    const r3 = spawnSync("bash", [testShardScript, "2", "0"], {
      cwd: repoRoot,
      env: { ...process.env, GO_BIN: missingPkg, GO_SHARD_DRY_RUN: "1" },
      encoding: "utf8",
    });
    assert.equal(r3.status, 1, "must fail closed when server/test is missing from go list output");

    // Malformed Go file referenced by go list must fail closed
    const badDir = join(work, "bad-test");
    mkdirSync(badDir, { recursive: true });
    writeFileSync(join(badDir, "broken_test.go"), "package test\nfunc TestBroken(t *testing.T) {\n");
    const badFileGo = makeFakeGo(
      work,
      "fake-go-bad-file",
      `
if [ "$1" = "list" ]; then
  printf 'github.com/opengent7/opengent/server/test\\t%s\\tbroken_test.go\\t\\n' ${JSON.stringify(badDir)}
  printf 'github.com/opengent7/opengent/server/internal/service\\t%s\\t\\t\\n' ${JSON.stringify(badDir)}
  exit 0
fi
exit 99
`,
    );
    const r4 = spawnSync("bash", [testShardScript, "2", "0"], {
      cwd: repoRoot,
      env: { ...process.env, GO_BIN: badFileGo, GO_SHARD_DRY_RUN: "1" },
      encoding: "utf8",
    });
    assert.equal(r4.status, 1, "must fail closed when parsing a test file fails");

    // Healthy fakeGo paired with failing sort (exit 17) must propagate exact exit code 17.
    const okDir = join(work, "ok-test");
    mkdirSync(okDir, { recursive: true });
    writeFileSync(join(okDir, "a_test.go"), "package x\nimport \"testing\"\nfunc TestA(t *testing.T) {}\n");
    writeFileSync(join(okDir, "s_test.go"), "package x\nimport \"testing\"\nfunc TestS(t *testing.T) {}\n");
    const healthyGo = makeFakeGo(
      work,
      "fake-go-healthy-for-sort",
      `
if [ "$1" = "list" ]; then
  printf 'github.com/opengent7/opengent/server/test\\t%s\\ta_test.go\\t\\n' ${JSON.stringify(okDir)}
  printf 'github.com/opengent7/opengent/server/internal/service\\t%s\\ts_test.go\\t\\n' ${JSON.stringify(okDir)}
  printf 'github.com/opengent7/opengent/server/internal/domain\\t/tmp/domain\\t\\t\\n'
  exit 0
fi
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

    // listTestsFromPackageMeta fails closed on malformed TSV
    const badTsv = join(work, "bad.tsv");
    writeFileSync(badTsv, "github.com/opengent7/opengent/server/test\n");
    assert.throws(() => listTestsFromPackageMeta(badTsv, "github.com/opengent7/opengent/server/test"), /malformed/);
  } finally {
    rmSync(work, { recursive: true, force: true });
  }
});

test("go-race-shard.sh uses zero-compile go list -race, shards factoryctl + packages with zero duplicates, handles empty shards, and propagates exact failure codes", () => {
  const work = mkdtempSync(join(tmpdir(), "og-ci-race-shard-"));
  try {
    const fcDir = join(work, "pkg-fc");
    mkdirSync(fcDir, { recursive: true });
    writeFileSync(
      join(fcDir, "factoryctl_test.go"),
      `package factoryctl
import "testing"
func TestMain(m *testing.M) {}
func TestRound21FinalRegressions(t *testing.T) {}
func TestLiveRepositoryFactorySpecValid(t *testing.T) {}
func FuzzFactory(f *testing.F) {}
func ExampleFactory() {
	// Output: ok
}
func BenchmarkIgnored(b *testing.B) {}
`,
    );

    const goLog = join(work, "race-go-invocations.log");
    const healthyRaceGo = makeFakeGo(
      work,
      "fake-go-race-healthy",
      `
echo "$*" >> ${JSON.stringify(goLog)}
if [ "$1" = "list" ] && [ "$2" = "-race" ] && [ "$3" = "-f" ]; then
  printf 'github.com/opengent7/opengent/server/internal/tools/factoryctl\\t%s\\tfactoryctl_test.go\\t\\n' ${JSON.stringify(fcDir)}
  printf 'github.com/opengent7/opengent/server/internal/operator\\t/tmp/op\\t\\t\\n'
  printf 'github.com/opengent7/opengent/server/internal/domain\\t/tmp/domain\\t\\t\\n'
  printf 'github.com/opengent7/opengent/server/internal/gateway\\t/tmp/gw\\t\\t\\n'
  exit 0
fi
if [ "$1" = "test" ]; then
  if [[ "$*" == *" -list "* ]]; then
    echo "unexpected compile-heavy go test -list invocation: $*" >&2
    exit 98
  fi
  exit 0
fi
echo "expected go list -race -f ... ./..., got: $*" >&2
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

    // Non-dry-run empty race shard must exit 0 without invoking go test at all.
    writeFileSync(goLog, "");
    const emptyRun = spawnSync("bash", [raceShardScript, "10", String(emptyShards[0])], {
      cwd: repoRoot,
      env: { ...process.env, GO_BIN: healthyRaceGo },
      encoding: "utf8",
    });
    assert.equal(emptyRun.status, 0, `empty race shard execution failed: ${emptyRun.stderr}`);
    const invocations = readFileSync(goLog, "utf8").trim().split(/\r?\n/);
    const testCalls = invocations.filter((line) => line.startsWith("test "));
    assert.deepEqual(testCalls, [], `empty race shard must not invoke go test: ${JSON.stringify(testCalls)}`);
    assert.equal(invocations.length, 1, `expected single go list call on empty race shard, got: ${JSON.stringify(invocations)}`);

    // Separate binary for failing go list -race
    const failRaceList = makeFakeGo(
      work,
      "fake-go-race-fail-list",
      `
if [ "$1" = "list" ] && [ "$2" = "-race" ]; then
  echo "list fail" >&2
  exit 4
fi
exit 99
`,
    );
    const rListFail = spawnSync("bash", [raceShardScript, "4", "0"], {
      cwd: repoRoot,
      env: { ...process.env, GO_BIN: failRaceList, GO_SHARD_DRY_RUN: "1" },
      encoding: "utf8",
    });
    assert.equal(rListFail.status, 4, "go list -race failure must propagate exit code 4");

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
