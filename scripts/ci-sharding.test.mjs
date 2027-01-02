import assert from "node:assert/strict";
import { chmodSync, mkdirSync, mkdtempSync, readdirSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { availableParallelism, tmpdir } from "node:os";
import { dirname, join, resolve } from "node:path";
import { spawn } from "node:child_process";
import { describe, test } from "node:test";
import { fileURLToPath } from "node:url";

import {
  FALLBACK_EXIT_CODE,
  FallbackError,
  extractGoTestFunctions,
  listTestsFromFiles,
  listTestsFromPackageMeta,
} from "./ci/list-go-tests.mjs";
import {
  WEB_E2E_DURATIONS,
  WEB_UNIT_DURATIONS,
  assignShards,
  discoverFiles,
  escapePlaywrightFileRegex,
  parseFileList,
} from "./ci/web-shard.mjs";
import {
  extractZipSafely,
  parseNextLink,
  selectLatestArtifact,
  waitForWorkflowArtifact,
} from "./ci/wait-workflow-artifact.mjs";


const MAX_CAPTURE_BYTES = 16 * 1024 * 1024;

function spawnAsync(cmd, args, opts = {}) {
  return new Promise((resolve, reject) => {
    const child = spawn(cmd, args, { ...opts, stdio: ["ignore", "pipe", "pipe"] });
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
    child.on("error", reject);
    child.on("close", (code, signal) => {
      if (overflowed) {
        reject(new Error(`${cmd} output exceeded ${MAX_CAPTURE_BYTES} bytes`));
        return;
      }
      resolve({
        status: code,
        signal,
        stdout: Buffer.concat(stdoutChunks).toString("utf8"),
        stderr: Buffer.concat(stderrChunks).toString("utf8"),
      });
    });
  });
}

async function awaitAllSettledOrThrow(promises) {
  const settled = await Promise.allSettled(promises);
  const errors = settled.filter((r) => r.status === "rejected").map((r) => r.reason);
  if (errors.length === 1) throw errors[0];
  if (errors.length > 1) throw new AggregateError(errors, `${errors.length} parallel tasks failed`);
  return settled.map((r) => r.value);
}

const repoRoot = resolve(dirname(fileURLToPath(import.meta.url)), "..");
const testShardScript = join(repoRoot, "scripts/ci/go-test-shard.sh");
const raceShardScript = join(repoRoot, "scripts/ci/go-race-shard.sh");
const listGoTestsScript = join(repoRoot, "scripts/ci/list-go-tests.mjs");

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

describe("scripts-suite: ci-sharding", { concurrency: Math.max(2, Math.min(6, availableParallelism())) }, () => {
test("list-go-tests.mjs matches Go test/fuzz discovery rules including TestMain(*testing.T), empty results, and local type aliases without false fallbacks on non-test helpers/methods", async () => {
  const standardSrc = `
package sample_test

import "testing"

func TestMain(m *testing.M) {}
func Test(t *testing.T) {}
func TestAlpha(t *testing.T) {}
func Test_underscore(*testing.T) {}
func Test123(_ *testing.T) {}
func Test中文(t *testing.T) {}
func TestEmptyResult(t *testing.T) () {}
func TestMultiline(
	t *testing.T,
) {}

// Non-test functions and methods that Go ignores (must NOT trigger fallback)
func Testlowercase(t *testing.T) {}
func Examplehelper() {}
type holder struct{}
func (h *holder) TestMethod(t *testing.T) {}
func (h *holder) ExampleFoo() {}

// Ignored strings and comments
var rawFake = \`
func TestInsideRawString(t *testing.T) {}
func ExampleInsideRawString() {}
\`
/*
func TestInsideBlockComment(t *testing.T) {}
func ExampleInsideBlockComment() {}
*/
// func TestInsideLineComment(t *testing.T) {}
// func ExampleInsideLineComment() {}

func structReturnHelper() struct{ A int } {
	return struct{ A int }{A: 1}
}
func TestAfterStructReturn(t *testing.T) {}

// Fuzz
func Fuzz(f *testing.F) {}
func FuzzParse(f *testing.F) {}
func Fuzzlowercase(f *testing.F) {}

// Benchmarks are ignored
func BenchmarkHotPath(b *testing.B) {}
`;

  assert.deepEqual(extractGoTestFunctions(standardSrc, "standard_test.go"), [
    "Test",
    "TestAlpha",
    "Test_underscore",
    "Test123",
    "Test中文",
    "TestEmptyResult",
    "TestMultiline",
    "TestAfterStructReturn",
    "Fuzz",
    "FuzzParse",
  ]);

  // TestMain(*testing.T) IS a normal Go test (only TestMain(*testing.M) is excluded).
  const testMainAsTest = `
package main_as_test
import "testing"
func TestMain(t *testing.T) {}
func TestOther(t *testing.T) {}
`;
  assert.deepEqual(extractGoTestFunctions(testMainAsTest, "main_as_test.go"), ["TestMain", "TestOther"]);

  // Aliased testing import
  const aliasSrc = `
package alias_test
import mytest "testing"
func TestAliased(t *mytest.T) {}
func FuzzAliased(f *mytest.F) {}
`;
  assert.deepEqual(extractGoTestFunctions(aliasSrc, "alias_test.go"), ["TestAliased", "FuzzAliased"]);

  // Dot-imported testing
  const dotSrc = `
package dot_test
import . "testing"
func TestMain(m *M) {}
func TestDotNamed(t *T) {}
func TestDotUnnamed(*T) {}
func FuzzDot(f *F) {}
`;
  assert.deepEqual(extractGoTestFunctions(dotSrc, "dot_test.go"), ["TestDotNamed", "TestDotUnnamed", "FuzzDot"]);

  // Local type aliases: type T = testing.T, type F = testing.F, type M = testing.M
  const localTypeAliasSrc = `
package local_alias
import "testing"
type (
	T = testing.T
	F = testing.F
	M = testing.M
)
func TestMain(m *M) {}
func TestLocalAlias(t *T) {}
func FuzzLocalAlias(f *F) {}
`;
  assert.deepEqual(extractGoTestFunctions(localTypeAliasSrc, "local_alias_test.go"), [
    "TestLocalAlias",
    "FuzzLocalAlias",
  ]);

  // Cross-file local type alias within the same package works, but does NOT leak into `_test` external package.
  const work = mkdtempSync(join(tmpdir(), "og-ci-alias-"));
  try {
    const f1 = join(work, "defs_test.go");
    const f2 = join(work, "use_test.go");
    const f3 = join(work, "ext_test.go");
    writeFileSync(f1, 'package foo\nimport "testing"\ntype T = testing.T\n');
    writeFileSync(f2, "package foo\nfunc TestCrossFileAlias(t *T) {}\n");
    writeFileSync(f3, "package foo_test\nfunc TestLeakedAlias(t *T) {}\n");

    assert.deepEqual(listTestsFromFiles([f1, f2]), ["TestCrossFileAlias"]);
    assert.throws(() => listTestsFromFiles([f1, f2, f3]), (err) => err instanceof FallbackError);
  } finally {
    rmSync(work, { recursive: true, force: true });
  }
});

test("list-go-tests.mjs exits 65 (FallbackError) for any top-level Example* or malformed/generic/unproved Test*/Fuzz* and fails closed on syntax errors", async () => {
  const fallbackCases = [
    ["Example()", "package p\nfunc Example() {\n\t// Output: ok\n}\n"],
    ["Example_inline()", "package p\nfunc Example_inline() {\n\t/* Output: ok */ // more\n}\n"],
    ["Example_empty() ()", "package p\nfunc Example_empty() () {\n\t// Output: ok\n}\n"],
    ["Example_directive()", "package p\nfunc Example_directive() {\n\t//nolint:foo\n\t// Output: ok\n}\n"],
    ["Example_spacing()", "package p\nfunc Example_spacing() {\n\t// Unordered  output: ok\n}\n"],
    ["Example_blank()", "package p\nfunc Example_blank() {}\n"],
    ["generic example", "package p\nfunc ExampleGen[T any]() {\n\t// Output: ok\n}\n"],
    ["generic test", 'package p\nimport "testing"\nfunc TestGen[T any](t *testing.T) {}\n'],
    ["generic fuzz", 'package p\nimport "testing"\nfunc FuzzGen[T any](f *testing.F) {}\n'],
    ["extra param", 'package p\nimport "testing"\nfunc TestHelper(t *testing.T, extra int) {}\n'],
    ["return value", 'package p\nimport "testing"\nfunc TestReturns(t *testing.T) bool { return true }\n'],
    ["wrong fuzz param", 'package p\nimport "testing"\nfunc FuzzWrong(t *testing.T) {}\n'],
    ["wrong TestMain param", 'package p\nimport "testing"\nfunc TestMain(x int) {}\n'],
    ["fake testing import", 'package p\nimport "example.com/fake/testing"\nfunc TestFakePkg(t *testing.T) {}\n'],
    ["blank testing import", 'package p\nimport _ "testing"\nfunc TestBlank(t *testing.T) {}\n'],
    ["unproved external alias", 'package p\nimport "example.com/other"\nfunc TestOther(t *other.T) {}\n'],
  ];

  for (const [label, src] of fallbackCases) {
    assert.throws(
      () => extractGoTestFunctions(src, `${label}.go`),
      (err) => err instanceof FallbackError && err.exitCode === FALLBACK_EXIT_CODE,
      `expected FallbackError (exit ${FALLBACK_EXIT_CODE}) for ${label}`,
    );
  }

  // CLI exits with exact FALLBACK_EXIT_CODE (65) on Example* and generic Test*
  const work = mkdtempSync(join(tmpdir(), "og-ci-fallback-cli-"));
  try {
    const exFile = join(work, "ex_test.go");
    writeFileSync(exFile, "package p\nfunc Example_inline() {\n\t/* Output: ok */ // more\n}\n");
    const rEx = await spawnAsync(process.execPath, [listGoTestsScript, exFile], { encoding: "utf8" });
    assert.equal(rEx.status, FALLBACK_EXIT_CODE, `expected exit ${FALLBACK_EXIT_CODE} for Example*, got ${rEx.status}: ${rEx.stderr}`);

    const genFile = join(work, "gen_test.go");
    writeFileSync(genFile, 'package p\nimport "testing"\nfunc TestGen[T any](t *testing.T) {}\n');
    const rGen = await spawnAsync(process.execPath, [listGoTestsScript, genFile], { encoding: "utf8" });
    assert.equal(rGen.status, FALLBACK_EXIT_CODE, `expected exit ${FALLBACK_EXIT_CODE} for generic Test*, got ${rGen.status}: ${rGen.stderr}`);
  } finally {
    rmSync(work, { recursive: true, force: true });
  }

  // Syntax errors throw regular Error (exit 1, fail closed)
  assert.throws(() => extractGoTestFunctions("package x\nvar s = `unterminated", "bad1.go"), /unterminated raw string/);
  assert.throws(() => extractGoTestFunctions("package x\n/* unterminated", "bad2.go"), /unterminated block comment/);
  assert.throws(() => extractGoTestFunctions("package x\nfunc TestX(t *testing.T) {", "bad3.go"), /unbalanced '\{' \/ '\}'/);
  assert.throws(() => extractGoTestFunctions('package x\nvar s = "bad\\\n"', "bad4.go"), /invalid escape/);
});

test("differential parity vs real go test -vet=off -list '.*': direct match on TestMain/aliases and automatic fallback match on Example* comment nuances", async (t) => {
  const goCheck = await spawnAsync("go", ["version"], { encoding: "utf8" });
  if (goCheck.status !== 0) {
    t.skip("go binary not available in PATH");
    return;
  }

  const work = mkdtempSync(join(tmpdir(), "og-ci-diff-parity-"));
  try {
    writeFileSync(join(work, "go.mod"), "module example.com/diffparity\n\ngo 1.21\n");

    // 1) Pure Test*/Fuzz* package with TestMain(*testing.T), empty result list, local aliases, and ignored Examplehelper/methods
    const okDir = join(work, "okpkg");
    mkdirSync(okDir, { recursive: true });
    const okFile = join(okDir, "parity_test.go");
    writeFileSync(
      okFile,
      `package okpkg

import "testing"

type T = testing.T
type F = testing.F

func TestMain(t *testing.T) {}
func TestEmptyResult(t *testing.T) () {}
func TestAlias(t *T) {}
func FuzzAlias(f *F) {}
func Examplehelper() {}
type holder struct{}
func (holder) ExampleMethod() {}
`,
    );

    const goRes = await spawnAsync("go", ["test", "-vet=off", "-list", ".*", "./okpkg"], {
      cwd: work,
      encoding: "utf8",
    });
    assert.equal(goRes.status, 0, `go test -list failed: ${goRes.stderr}`);
    const goListed = goRes.stdout
      .split(/\r?\n/)
      .filter((line) => /^(Test|Fuzz|Example)/.test(line))
      .sort();
    const fastListed = listTestsFromFiles([okFile]).sort();
    assert.deepEqual(fastListed, goListed, "list-go-tests.mjs must match real go test -list 100%");

    // 2) Package with tricky Example* comment cases (inline block comment, reverse, blank, empty result list, directive, spacing):
    //    list-go-tests.mjs MUST exit 65 -> shard scripts delegate to native `go test -list '.*'` -> 0 diff!
    const exDir = join(work, "expkg");
    mkdirSync(exDir, { recursive: true });
    const exFile = join(exDir, "examples_test.go");
    writeFileSync(
      exFile,
      `package expkg

import (
	"fmt"
	"testing"
)

func TestWithExamples(t *testing.T) {}

func Example_inline() {
	fmt.Println("ok")
	/* Output: ok */ // more
}

func Example_reverse() {
	fmt.Println("ok")
	// more
	/* Output: ok */
}

func Example_blank() {
	fmt.Println("ok")
	// description

	// Output: ok
}

func Example_empty() () {
	fmt.Println("ok")
	// Output: ok
}

func Example_directive() {
	fmt.Println("ok")
	//nolint:foo
	// Output: ok
}

func Example_spacing() {
	fmt.Println("ok")
	// Unordered  output: ok
}
`,
    );

    assert.throws(
      () => listTestsFromFiles([exFile]),
      (err) => err instanceof FallbackError && err.exitCode === FALLBACK_EXIT_CODE,
      "package with Example* must trigger FallbackError (exit 65)",
    );

    const nativeExRes = await spawnAsync("go", ["test", "-vet=off", "-list", ".*", "./expkg"], {
      cwd: work,
      encoding: "utf8",
    });
    assert.equal(nativeExRes.status, 0, `native go test -list on expkg failed: ${nativeExRes.stderr}`);
    const expectedExNames = nativeExRes.stdout
      .split(/\r?\n/)
      .filter((line) => /^(Test|Fuzz|Example)/.test(line))
      .sort();
    assert.ok(expectedExNames.includes("TestWithExamples"));
    assert.ok(expectedExNames.includes("Example_blank"));
    assert.ok(expectedExNames.includes("Example_empty"));
    assert.ok(expectedExNames.includes("Example_directive"));
    assert.ok(!expectedExNames.includes("Example_spacing"));

    // Drive go-test-shard.sh against a fakeGo that delegates `-list` to real `go test -vet=off -list '.*' ./expkg`
    const svcDir = join(work, "svc");
    mkdirSync(svcDir, { recursive: true });
    writeFileSync(join(svcDir, "svc_test.go"), 'package svc\nimport "testing"\nfunc TestSvcOnly(t *testing.T) {}\n');
    const proxyGo = makeFakeGo(
      work,
      "proxy-go-example-fallback",
      `
if [ "$1" = "list" ] && [ "$2" = "-tags=integration" ]; then
  printf 'github.com/opengent7/opengent/server/test\\t%s\\texamples_test.go\\t\\n' ${JSON.stringify(exDir)}
  printf 'github.com/opengent7/opengent/server/internal/service\\t%s\\tsvc_test.go\\t\\n' ${JSON.stringify(svcDir)}
  exit 0
fi
if [ "$1" = "test" ] && [ "$2" = "-tags=integration" ] && [ "$3" = "-list" ] && [ "$5" = "./test" ]; then
  cd ${JSON.stringify(work)}
  exec go test -vet=off -list '.*' ./expkg
fi
echo "unexpected go invocation: $*" >&2
exit 99
`,
    );
    const shardedExNames = [];
    for (let i = 0; i < 2; i++) {
      const r = await spawnAsync("bash", [testShardScript, "2", String(i)], {
        cwd: repoRoot,
        env: { ...process.env, GO_BIN: proxyGo, GO_SHARD_DRY_RUN: "1" },
        encoding: "utf8",
      });
      assert.equal(r.status, 0, `go-test-shard.sh Example* fallback shard ${i} failed: ${r.stderr}`);
      for (const line of r.stdout.split(/\r?\n/)) {
        if (line.startsWith("TST ")) shardedExNames.push(line.slice(4));
      }
    }
    assert.deepEqual(shardedExNames.sort(), expectedExNames, "go-test-shard.sh Example* fallback must match native go test -list 100%");

    // 3) Generic test function: both list-go-tests.mjs (FallbackError) and real go test -list fail closed.
    const badDir = join(work, "badpkg");
    mkdirSync(badDir, { recursive: true });
    const badFile = join(badDir, "bad_test.go");
    writeFileSync(badFile, 'package badpkg\nimport "testing"\nfunc TestFoo[T any](t *testing.T) {}\n');

    assert.throws(() => listTestsFromFiles([badFile]), (err) => err instanceof FallbackError);
    const badGoRes = await spawnAsync("go", ["test", "-vet=off", "-list", ".*", "./badpkg"], {
      cwd: work,
      encoding: "utf8",
    });
    assert.notEqual(badGoRes.status, 0, "real go test -list must reject generic TestFoo[T any]");
  } finally {
    rmSync(work, { recursive: true, force: true });
  }
});

test("list-go-tests.mjs parses all real repository test files in sharded packages with zero fallback and excludes TestMain(*testing.M)", async () => {
  const dirs = [
    join(repoRoot, "server/test"),
    join(repoRoot, "server/internal/service"),
    join(repoRoot, "server/internal/lifecycle"),
    join(repoRoot, "server/internal/tools/factoryctl"),
  ];
  for (const dir of dirs) {
    const files = readdirSync(dir)
      .filter((f) => f.endsWith("_test.go"))
      .map((f) => join(dir, f));
    assert.ok(files.length > 0, `expected *_test.go files in ${dir}`);
    const funcs = listTestsFromFiles(files);
    assert.ok(funcs.length > 0, `expected discovered tests in ${dir}`);
    assert.ok(!funcs.includes("TestMain"), `TestMain(*testing.M) must not be listed in ${dir}`);
  }
});

test("go-test-shard.sh uses zero-compile go list, partitions all packages/Test/Fuzz without drops or duplicates, handles true empty shards, and runs sdk/go once", async () => {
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
      join(testDir, "extra_x_test.go"),
      `package test_test
import "testing"
func TestExternalPkg(t *testing.T) {}
`,
    );
    writeFileSync(
      join(svcDir, "svc_test.go"),
      `package service
import "testing"
func TestSvcUnit(t *testing.T) {}
func TestSvcIntegration(t *testing.T) {}
func FuzzSvc(f *testing.F) {}
func TestSvcExtra(t *testing.T) {}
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
  printf 'github.com/opengent7/opengent/server/test\\t%s\\talpha_test.go\\textra_x_test.go\\n' ${JSON.stringify(testDir)}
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
      const res = await spawnAsync("bash", [testShardScript, "12", String(i)], {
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
    assert.deepEqual(svcs.sort(), ["FuzzSvc", "TestSvcExtra", "TestSvcIntegration", "TestSvcUnit"]);
    assert.deepEqual(tsts.sort(), ["FuzzParse", "TestAlpha", "TestAlphaSub", "TestExternalPkg"]);
    assert.equal(sdkRuns, 1, "sdk/go must run on exactly one shard");

    // Verify executing a true empty shard WITHOUT DRY_RUN exits 0 and NEVER invokes `go test` at all.
    writeFileSync(goLog, "");
    const emptyRun = await spawnAsync("bash", [testShardScript, "12", String(emptyShards[0])], {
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

test("go-test-shard.sh falls back to native go test -list on Example*/unrecognized/empty signatures, fails closed on compiler errors, and never drops an empty heavy package", async () => {
  const work = mkdtempSync(join(tmpdir(), "og-ci-shard-fallback-"));
  try {
    const testDir = join(work, "pkg-test");
    const svcDir = join(work, "pkg-svc");
    mkdirSync(testDir, { recursive: true });
    mkdirSync(svcDir, { recursive: true });

    writeFileSync(join(testDir, "gen_test.go"), 'package test\nimport "testing"\nfunc TestGen[T any](t *testing.T) {}\n');
    writeFileSync(join(svcDir, "svc_test.go"), 'package service\nimport "testing"\nfunc TestSvc(t *testing.T) {}\n');

    // 1) When native `go test -list` fails (as Go does for TestGen[T any]), script fails closed with native exit code.
    const failNativeGo = makeFakeGo(
      work,
      "fake-go-fallback-fail",
      `
if [ "$1" = "list" ]; then
  printf 'github.com/opengent7/opengent/server/test\\t%s\\tgen_test.go\\t\\n' ${JSON.stringify(testDir)}
  printf 'github.com/opengent7/opengent/server/internal/service\\t%s\\tsvc_test.go\\t\\n' ${JSON.stringify(svcDir)}
  exit 0
fi
if [ "$1" = "test" ] && [ "$2" = "-tags=integration" ] && [ "$3" = "-list" ] && [ "$5" = "./test" ]; then
  echo "wrong signature for TestGen, test functions cannot have type parameters" >&2
  exit 2
fi
exit 99
`,
    );
    const rFail = await spawnAsync("bash", [testShardScript, "2", "0"], {
      cwd: repoRoot,
      env: { ...process.env, GO_BIN: failNativeGo, GO_SHARD_DRY_RUN: "1" },
      encoding: "utf8",
    });
    assert.equal(rFail.status, 2, `must fail closed with native go test -list exit code 2, got ${rFail.status}`);

    // 2) When native `go test -list` succeeds (e.g. Example* or external package type alias), tests & examples are discovered via fallback.
    const okNativeGo = makeFakeGo(
      work,
      "fake-go-fallback-ok",
      `
if [ "$1" = "list" ]; then
  printf 'github.com/opengent7/opengent/server/test\\t%s\\tgen_test.go\\t\\n' ${JSON.stringify(testDir)}
  printf 'github.com/opengent7/opengent/server/internal/service\\t%s\\tsvc_test.go\\t\\n' ${JSON.stringify(svcDir)}
  exit 0
fi
if [ "$1" = "test" ] && [ "$2" = "-tags=integration" ] && [ "$3" = "-list" ] && [ "$5" = "./test" ]; then
  printf '%s\\n' TestFromFallback ExampleFromFallback
  exit 0
fi
exit 99
`,
    );
    const seenTst = [];
    for (let i = 0; i < 2; i++) {
      const rOk = await spawnAsync("bash", [testShardScript, "2", String(i)], {
        cwd: repoRoot,
        env: { ...process.env, GO_BIN: okNativeGo, GO_SHARD_DRY_RUN: "1" },
        encoding: "utf8",
      });
      assert.equal(rOk.status, 0, `fallback shard ${i} failed: ${rOk.stderr}`);
      for (const line of rOk.stdout.split(/\r?\n/)) {
        if (line.startsWith("TST ")) seenTst.push(line.slice(4));
      }
    }
    assert.deepEqual(seenTst.sort(), ["ExampleFromFallback", "TestFromFallback"]);

    // 3) If a present heavy package has zero discovered tests even after fallback, keep the whole package scheduled (never silently drop).
    const emptyPkgDir = join(work, "pkg-empty");
    mkdirSync(emptyPkgDir, { recursive: true });
    writeFileSync(join(emptyPkgDir, "bench_test.go"), 'package test\nimport "testing"\nfunc BenchmarkOnly(b *testing.B) {}\n');
    const emptyNativeGo = makeFakeGo(
      work,
      "fake-go-empty-heavy",
      `
if [ "$1" = "list" ]; then
  printf 'github.com/opengent7/opengent/server/test\\t%s\\tbench_test.go\\t\\n' ${JSON.stringify(emptyPkgDir)}
  printf 'github.com/opengent7/opengent/server/internal/service\\t%s\\tsvc_test.go\\t\\n' ${JSON.stringify(svcDir)}
  exit 0
fi
if [ "$1" = "test" ] && [ "$2" = "-tags=integration" ] && [ "$3" = "-list" ] && [ "$5" = "./test" ]; then
  printf '%s\\n' BenchmarkOnly
  exit 0
fi
exit 99
`,
    );
    const keptPkgs = [];
    for (let i = 0; i < 2; i++) {
      const rKeep = await spawnAsync("bash", [testShardScript, "2", String(i)], {
        cwd: repoRoot,
        env: { ...process.env, GO_BIN: emptyNativeGo, GO_SHARD_DRY_RUN: "1" },
        encoding: "utf8",
      });
      assert.equal(rKeep.status, 0, `empty heavy package shard ${i} failed: ${rKeep.stderr}`);
      for (const line of rKeep.stdout.split(/\r?\n/)) {
        if (line.startsWith("PKG ")) keptPkgs.push(line.slice(4));
      }
    }
    assert.deepEqual(keptPkgs, ["github.com/opengent7/opengent/server/test"]);
  } finally {
    rmSync(work, { recursive: true, force: true });
  }
});

test("go-test-shard.sh fails closed when go list, test file parsing, missing package, or sort fails", async () => {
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
    const r1 = await spawnAsync("bash", [testShardScript, "2", "0"], {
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
    const r2 = await spawnAsync("bash", [testShardScript, "2", "0"], {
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
    const r3 = await spawnAsync("bash", [testShardScript, "2", "0"], {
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
    const r4 = await spawnAsync("bash", [testShardScript, "2", "0"], {
      cwd: repoRoot,
      env: { ...process.env, GO_BIN: badFileGo, GO_SHARD_DRY_RUN: "1" },
      encoding: "utf8",
    });
    assert.equal(r4.status, 1, "must fail closed when parsing a test file fails");

    // Healthy fakeGo paired with failing sort (exit 17) must propagate exact exit code 17.
    const okDir = join(work, "ok-test");
    mkdirSync(okDir, { recursive: true });
    writeFileSync(join(okDir, "a_test.go"), 'package x\nimport "testing"\nfunc TestA(t *testing.T) {}\n');
    writeFileSync(join(okDir, "s_test.go"), 'package x\nimport "testing"\nfunc TestS(t *testing.T) {}\n');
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
    const rSort = await spawnAsync("bash", [testShardScript, "2", "0"], {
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

test("go-race-shard.sh uses zero-compile go list -race, shards factoryctl + packages with zero duplicates, falls back cleanly on Example*/malformed signatures, and propagates exact failure codes", async () => {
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
func TestFactoryExtra(t *testing.T) {}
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
      const res = await spawnAsync("bash", [raceShardScript, "10", String(i)], {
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
      "FuzzFactory",
      "TestFactoryExtra",
      "TestLiveRepositoryFactorySpecValid",
      "TestRound21FinalRegressions",
    ]);
    assert.equal(sdkRuns, 1, "sdk/go race tests must run on shard 0 only");

    // Non-dry-run empty race shard must exit 0 without invoking go test at all.
    writeFileSync(goLog, "");
    const emptyRun = await spawnAsync("bash", [raceShardScript, "10", String(emptyShards[0])], {
      cwd: repoRoot,
      env: { ...process.env, GO_BIN: healthyRaceGo },
      encoding: "utf8",
    });
    assert.equal(emptyRun.status, 0, `empty race shard execution failed: ${emptyRun.stderr}`);
    const invocations = readFileSync(goLog, "utf8").trim().split(/\r?\n/);
    const testCalls = invocations.filter((line) => line.startsWith("test "));
    assert.deepEqual(testCalls, [], `empty race shard must not invoke go test: ${JSON.stringify(testCalls)}`);
    assert.equal(invocations.length, 1, `expected single go list call on empty race shard, got: ${JSON.stringify(invocations)}`);

    // Example* in factoryctl triggers fallback to native go test -race -list and includes discovered examples
    const exFcDir = join(work, "pkg-fc-ex");
    mkdirSync(exFcDir, { recursive: true });
    writeFileSync(join(exFcDir, "ex_test.go"), "package factoryctl\nfunc ExampleFactory() {\n\t// Output: ok\n}\n");
    const exFcGo = makeFakeGo(
      work,
      "fake-go-race-example-fallback",
      `
if [ "$1" = "list" ] && [ "$2" = "-race" ]; then
  printf 'github.com/opengent7/opengent/server/internal/tools/factoryctl\\t%s\\tex_test.go\\t\\n' ${JSON.stringify(exFcDir)}
  printf 'github.com/opengent7/opengent/server/internal/domain\\t/tmp/domain\\t\\t\\n'
  exit 0
fi
if [ "$1" = "test" ] && [ "$2" = "-race" ] && [ "$3" = "-list" ] && [ "$5" = "./internal/tools/factoryctl" ]; then
  printf '%s\\n' ExampleFactory
  exit 0
fi
exit 99
`,
    );
    const seenFallbackFc = [];
    for (let i = 0; i < 2; i++) {
      const rEx = await spawnAsync("bash", [raceShardScript, "2", String(i)], {
        cwd: repoRoot,
        env: { ...process.env, GO_BIN: exFcGo, GO_SHARD_DRY_RUN: "1" },
        encoding: "utf8",
      });
      assert.equal(rEx.status, 0, `factoryctl Example* fallback shard ${i} failed: ${rEx.stderr}`);
      for (const line of rEx.stdout.split(/\r?\n/)) {
        if (line.startsWith("FC ")) seenFallbackFc.push(line.slice(3));
      }
    }
    assert.deepEqual(seenFallbackFc, ["ExampleFactory"]);

    // Fallback on generic/malformed factoryctl test fails closed with native exit code 4
    const badFcDir = join(work, "pkg-fc-bad");
    mkdirSync(badFcDir, { recursive: true });
    writeFileSync(join(badFcDir, "bad_test.go"), 'package factoryctl\nimport "testing"\nfunc TestGen[T any](t *testing.T) {}\n');
    const failFcFallback = makeFakeGo(
      work,
      "fake-go-race-fallback-fail",
      `
if [ "$1" = "list" ] && [ "$2" = "-race" ]; then
  printf 'github.com/opengent7/opengent/server/internal/tools/factoryctl\\t%s\\tbad_test.go\\t\\n' ${JSON.stringify(badFcDir)}
  printf 'github.com/opengent7/opengent/server/internal/domain\\t/tmp/domain\\t\\t\\n'
  exit 0
fi
if [ "$1" = "test" ] && [ "$2" = "-race" ] && [ "$3" = "-list" ] && [ "$5" = "./internal/tools/factoryctl" ]; then
  echo "wrong signature for TestGen" >&2
  exit 4
fi
exit 99
`,
    );
    const rFcFallbackFail = await spawnAsync("bash", [raceShardScript, "4", "0"], {
      cwd: repoRoot,
      env: { ...process.env, GO_BIN: failFcFallback, GO_SHARD_DRY_RUN: "1" },
      encoding: "utf8",
    });
    assert.equal(rFcFallbackFail.status, 4, "factoryctl fallback failure must propagate exit code 4");

    // Separate binary for failing go list -race
    const failRaceList = makeFakeGo(
      work,
      "fake-go-race-fail-list",
      `
if [ "$1" = "list" ] && [ "$2" = "-race" ]; then
  echo "list fail" >&2
  exit 5
fi
exit 99
`,
    );
    const rListFail = await spawnAsync("bash", [raceShardScript, "4", "0"], {
      cwd: repoRoot,
      env: { ...process.env, GO_BIN: failRaceList, GO_SHARD_DRY_RUN: "1" },
      encoding: "utf8",
    });
    assert.equal(rListFail.status, 5, "go list -race failure must propagate exit code 5");

    // Healthy binary paired with failing sort (exit 17) must propagate exact exit code 17.
    const sortDir = makeFailingSortDir(work, "fail-race-sort-dir", 17);
    const rSortFail = await spawnAsync("bash", [raceShardScript, "4", "0"], {
      cwd: repoRoot,
      env: { ...process.env, GO_BIN: healthyRaceGo, GO_SHARD_DRY_RUN: "1", PATH: `${sortDir}:${process.env.PATH}` },
      encoding: "utf8",
    });
    assert.equal(rSortFail.status, 17, `go-race-shard.sh must propagate exact sort exit code 17, got ${rSortFail.status} (${rSortFail.stderr})`);

    // Parallel phase execution in go-race-shard.sh must propagate non-zero exit from factoryctl even when pkgs passes.
    const failFcRaceGo = makeFakeGo(
      work,
      "fake-go-race-fail-fc",
      `
if [ "$1" = "list" ] && [ "$2" = "-race" ]; then
  printf 'github.com/opengent7/opengent/server/internal/tools/factoryctl\\t%s\\tfactoryctl_test.go\\t\\n' ${JSON.stringify(fcDir)}
  printf 'github.com/opengent7/opengent/server/internal/domain\\t/tmp/domain\\t\\t\\n'
  exit 0
fi
if [ "$1" = "test" ] && [ "$2" = "-race" ]; then
  if [[ "$*" == *"./internal/tools/factoryctl"* ]]; then
    echo "--- FAIL: TestFactoryExtra (0.01s)"
    exit 9
  fi
  echo "ok github.com/opengent7/opengent/server/internal/domain 0.01s"
  exit 0
fi
exit 99
`,
    );
    const rFcFail = await spawnAsync("bash", [raceShardScript, "1", "0"], {
      cwd: repoRoot,
      env: { ...process.env, GO_BIN: failFcRaceGo },
      encoding: "utf8",
    });
    assert.equal(rFcFail.status, 9, `go-race-shard.sh must propagate factoryctl phase exit code 9, got ${rFcFail.status}: ${rFcFail.stderr}`);

    // internal/service function-level sharding: partitions zero-drop/zero-dup, handles fallback, and propagates phase exit codes.
    const svcDir = join(work, "pkg-svc");
    mkdirSync(svcDir, { recursive: true });
    writeFileSync(
      join(svcDir, "service_test.go"),
      `package service
import "testing"
func TestMain(m *testing.M) {}
func TestSvcAlpha(t *testing.T) {}
func TestSvcBeta(t *testing.T) {}
func TestSvcGamma(t *testing.T) {}
func FuzzSvcParse(f *testing.F) {}
`,
    );
    writeFileSync(
      join(svcDir, "service_x_test.go"),
      `package service_test
import "testing"
func TestSvcAlpha(t *testing.T) {}
`,
    );
    const svcRaceGo = makeFakeGo(
      work,
      "fake-go-race-svc",
      `
if [ "$1" = "list" ] && [ "$2" = "-race" ] && [ "$3" = "-f" ]; then
  printf 'github.com/opengent7/opengent/server/internal/service\\t%s\\tservice_test.go\\tservice_x_test.go\\n' ${JSON.stringify(svcDir)}
  printf 'github.com/opengent7/opengent/server/internal/tools/factoryctl\\t%s\\tfactoryctl_test.go\\t\\n' ${JSON.stringify(fcDir)}
  printf 'github.com/opengent7/opengent/server/internal/domain\\t/tmp/domain\\t\\t\\n'
  exit 0
fi
if [ "$1" = "test" ] && [ "$2" = "-race" ]; then
  if [[ "$*" == *" -list "* ]]; then
    echo "unexpected compile-heavy go test -race -list: $*" >&2
    exit 98
  fi
  if [[ "$*" == *"./internal/service"* ]] && [ "\${FAIL_SVC:-0}" = "1" ]; then
    echo "--- FAIL: TestSvcBeta (0.01s)"
    exit 12
  fi
  exit 0
fi
exit 99
`,
    );
    for (const totalShards of [1, 2, 3, 10]) {
      const seenSvc = [];
      const seenSvcPkgs = [];
      for (let i = 0; i < totalShards; i++) {
        const rSvc = await spawnAsync("bash", [raceShardScript, String(totalShards), String(i)], {
          cwd: repoRoot,
          env: { ...process.env, GO_BIN: svcRaceGo, GO_SHARD_DRY_RUN: "1" },
          encoding: "utf8",
        });
        assert.equal(rSvc.status, 0, `service race shard ${i}/${totalShards} failed: ${rSvc.stderr}`);
        for (const line of rSvc.stdout.split(/\r?\n/)) {
          if (line.startsWith("SVC ")) seenSvc.push(line.slice(4));
          else if (line.startsWith("PKG ")) seenSvcPkgs.push(line.slice(4));
        }
      }
      assert.deepEqual(
        seenSvc.sort(),
        ["FuzzSvcParse", "TestSvcAlpha", "TestSvcBeta", "TestSvcGamma"],
        `shard count ${totalShards} must deduplicate matching TestGoFiles/XTestGoFiles names and partition with zero drops/dups`,
      );
      assert.deepEqual(seenSvcPkgs, ["github.com/opengent7/opengent/server/internal/domain"]);
    }

    const rSvcFail = await spawnAsync("bash", [raceShardScript, "1", "0"], {
      cwd: repoRoot,
      env: { ...process.env, GO_BIN: svcRaceGo, FAIL_SVC: "1" },
      encoding: "utf8",
    });
    assert.equal(rSvcFail.status, 12, `go-race-shard.sh must propagate service phase exit code 12, got ${rSvcFail.status}: ${rSvcFail.stderr}`);

    // Example* in internal/service falls back cleanly to go test -race -list ./internal/service
    const exSvcDir = join(work, "pkg-svc-ex");
    mkdirSync(exSvcDir, { recursive: true });
    writeFileSync(join(exSvcDir, "ex_test.go"), "package service\nfunc ExampleService() {\n\t// Output: ok\n}\n");
    const exSvcGo = makeFakeGo(
      work,
      "fake-go-race-svc-example",
      `
if [ "$1" = "list" ] && [ "$2" = "-race" ]; then
  printf 'github.com/opengent7/opengent/server/internal/service\\t%s\\tex_test.go\\t\\n' ${JSON.stringify(exSvcDir)}
  printf 'github.com/opengent7/opengent/server/internal/domain\\t/tmp/domain\\t\\t\\n'
  exit 0
fi
if [ "$1" = "test" ] && [ "$2" = "-race" ] && [ "$3" = "-list" ] && [ "$5" = "./internal/service" ]; then
  printf '%s\\n' ExampleService
  exit 0
fi
exit 99
`,
    );
    const seenFallbackSvc = [];
    for (let i = 0; i < 2; i++) {
      const rExSvc = await spawnAsync("bash", [raceShardScript, "2", String(i)], {
        cwd: repoRoot,
        env: { ...process.env, GO_BIN: exSvcGo, GO_SHARD_DRY_RUN: "1" },
        encoding: "utf8",
      });
      assert.equal(rExSvc.status, 0, `service Example* fallback shard ${i} failed: ${rExSvc.stderr}`);
      for (const line of rExSvc.stdout.split(/\r?\n/)) {
        if (line.startsWith("SVC ")) seenFallbackSvc.push(line.slice(4));
      }
    }
    assert.deepEqual(seenFallbackSvc, ["ExampleService"]);
  } finally {
    rmSync(work, { recursive: true, force: true });
  }
});

test("go-test-shard.sh shards internal/lifecycle and internal/store deterministically, isolates per-phase DBs with unique prefixes and scoped cleanup, unsets DB for pubsub/storetest, and propagates dedicated and parallel phase failures", async () => {
  const work = mkdtempSync(join(tmpdir(), "og-ci-lifecycle-parallel-"));
  try {
    const testDir = join(work, "pkg-test");
    const svcDir = join(work, "pkg-svc");
    const lcDir = join(work, "pkg-lc");
    const stDir = join(work, "pkg-st");
    mkdirSync(testDir, { recursive: true });
    mkdirSync(svcDir, { recursive: true });
    mkdirSync(lcDir, { recursive: true });
    mkdirSync(stDir, { recursive: true });

    writeFileSync(
      join(testDir, "t_test.go"),
      'package test\nimport "testing"\nfunc TestOne(t *testing.T) {}\nfunc TestTwo(t *testing.T) {}\n',
    );
    writeFileSync(
      join(svcDir, "s_test.go"),
      'package service\nimport "testing"\nfunc TestSvcOne(t *testing.T) {}\nfunc TestSvcTwo(t *testing.T) {}\n',
    );
    writeFileSync(
      join(lcDir, "l_test.go"),
      'package lifecycle\nimport "testing"\nfunc TestCustomImageDispatchEvidence(t *testing.T) {}\nfunc TestNodeRecoveryDataGeneration(t *testing.T) {}\nfunc TestLifecycleUnit(t *testing.T) {}\n',
    );
    writeFileSync(
      join(stDir, "st_test.go"),
      'package store\nimport "testing"\nfunc TestMigrationsRoundTrip(t *testing.T) {}\nfunc TestStoreUnit(t *testing.T) {}\n',
    );

    // S1: verify advisory-locked idempotent cluster-wide opengent_app role initialization before parallel phases
    const shardScriptSrc = readFileSync(testShardScript, "utf8");
    assert.match(
      shardScriptSrc,
      /pg_advisory_xact_lock\([\s\S]*CREATE ROLE opengent_app NOLOGIN[\s\S]*EXCEPTION WHEN duplicate_object/,
      "go-test-shard.sh must serialize cluster-wide opengent_app role creation with pg_advisory_xact_lock and duplicate_object guard",
    );

    // failRules is a list of [substringMatch, exitCode] pairs evaluated on `go test` arguments
    const makeShardGo = (dir, name, envLogPath, failRules = []) => {
      const ruleChecks = failRules
        .map(
          ([match, code]) => `
  if [[ "$*" == *${JSON.stringify(match)}* ]]; then
    echo "--- FAIL: TestForcedFailure_${code} (0.02s)"
    exit ${code}
  fi`,
        )
        .join("\n");
      return makeFakeGo(
        dir,
        name,
        `
if [ "$1" = "list" ] && [ "$2" = "-tags=integration" ]; then
  printf 'github.com/opengent7/opengent/server/test\\t%s\\tt_test.go\\t\\n' ${JSON.stringify(testDir)}
  printf 'github.com/opengent7/opengent/server/internal/service\\t%s\\ts_test.go\\t\\n' ${JSON.stringify(svcDir)}
  printf 'github.com/opengent7/opengent/server/internal/lifecycle\\t%s\\tl_test.go\\t\\n' ${JSON.stringify(lcDir)}
  printf 'github.com/opengent7/opengent/server/internal/store\\t%s\\tst_test.go\\t\\n' ${JSON.stringify(stDir)}
  printf 'github.com/opengent7/opengent/server/internal/domain\\t/tmp/domain\\t\\t\\n'
  printf 'github.com/opengent7/opengent/server/internal/eval\\t/tmp/eval\\t\\t\\n'
  printf 'github.com/opengent7/opengent/server/internal/http/handler\\t/tmp/handler\\t\\t\\n'
  printf 'github.com/opengent7/opengent/server/internal/modelgateway/replay\\t/tmp/replay\\t\\t\\n'
  printf 'github.com/opengent7/opengent/server/internal/pubsub\\t/tmp/pubsub\\t\\t\\n'
  printf 'github.com/opengent7/opengent/server/internal/store/storetest\\t/tmp/storetest\\t\\t\\n'
  exit 0
fi
if [ "$1" = "test" ]; then
  if [ "$2" = "-tags=integration" ] && [ "$3" = "-c" ] && [ "$4" = "-o" ]; then
    bin_path="$5"
    printf 'DB=%s ARGS=%s\\n' "\${OPENGENT_TEST_DATABASE_URL:-UNSET}" "$*" >> ${JSON.stringify(envLogPath)}
    cat >"$bin_path" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
printf 'DB=%s CWD=%s BIN_ARGS=%s\\n' "\${OPENGENT_TEST_DATABASE_URL:-UNSET}" "$(pwd)" "$*" >> ${JSON.stringify(envLogPath)}
echo "--- PASS: TestSubBatchOk (0.01s)"
exit 0
STUB
    chmod +x "$bin_path"
    exit 0
  fi
  printf 'DB=%s ARGS=%s\\n' "\${OPENGENT_TEST_DATABASE_URL:-UNSET}" "$*" >> ${JSON.stringify(envLogPath)}
${ruleChecks}
  echo "--- PASS: TestOk (0.01s)"
  exit 0
fi
exit 99
`,
      );
    };

    const baseURL = "postgres://opengent:opengent@127.0.0.1:5432/opengent?sslmode=disable";
    let caseSeq = 0;
    const runWithSharedDBCase = async (label, failRules = [], { failCreateOnCall = null } = {}) => {
      const caseDir = join(work, `case-${caseSeq++}-${label.replace(/[^a-zA-Z0-9_-]/g, "_")}`);
      mkdirSync(caseDir, { recursive: true });
      const cCreateLog = join(caseDir, "created-dbs.log");
      const cDropLog = join(caseDir, "dropped-dbs.log");
      const cEnvLog = join(caseDir, "phase-envs.log");
      writeFileSync(cCreateLog, "");
      writeFileSync(cDropLog, "");
      writeFileSync(cEnvLog, "");
      let createBin;
      if (failCreateOnCall !== null) {
        const counterFile = join(caseDir, "create.count");
        writeFileSync(counterFile, "0");
        createBin = makeFakeGo(
          caseDir,
          "fake-create-db",
          `
n=$(cat ${JSON.stringify(counterFile)})
n=$((n + 1))
echo "$n" > ${JSON.stringify(counterFile)}
if [ "$n" -eq ${failCreateOnCall} ]; then
  echo "ERROR: database $2 already exists" >&2
  exit 23
fi
echo "$2" >> ${JSON.stringify(cCreateLog)}
`,
        );
      } else {
        createBin = makeFakeGo(caseDir, "fake-create-db", `echo "$2" >> ${JSON.stringify(cCreateLog)}`);
      }
      const dropBin = makeFakeGo(
        caseDir,
        "fake-drop-db",
        `shift; for d in "$@"; do echo "$d" >> ${JSON.stringify(cDropLog)}; done`,
      );
      const goBin = makeShardGo(caseDir, "fake-go", cEnvLog, failRules);
      const res = await spawnAsync("bash", [testShardScript, "1", "0"], {
        cwd: repoRoot,
        env: {
          ...process.env,
          GO_BIN: goBin,
          OPENGENT_TEST_DATABASE_URL: baseURL,
          PG_CREATE_DB_CMD: createBin,
          PG_DROP_DB_CMD: dropBin,
        },
        encoding: "utf8",
      });
      const createdTokens = readFileSync(cCreateLog, "utf8").trim().split(/\r?\n/).filter(Boolean);
      const droppedTokens = readFileSync(cDropLog, "utf8").trim().split(/\r?\n/).filter(Boolean);
      const envLines = readFileSync(cEnvLog, "utf8").trim().split(/\r?\n/).filter(Boolean);
      return { res, createdTokens, droppedTokens, envLines };
    };

    // 1) Dry-run determinism & 100% lifecycle/store partitioning without drops or duplicates
    const okGoDry = makeShardGo(work, "fake-go-ok-dry", join(work, "dry-env.log"));
    const runDryPartition = async () => {
      const shardResults = await awaitAllSettledOrThrow(
        [0, 1, 2].map((i) =>
          spawnAsync("bash", [testShardScript, "3", String(i)], {
            cwd: repoRoot,
            env: { ...process.env, GO_BIN: okGoDry, GO_SHARD_DRY_RUN: "1" },
            encoding: "utf8",
          }),
        ),
      );
      const seen = { pkg: [], svc: [], lc: [], st: [], tst: [], sdk: 0 };
      for (let i = 0; i < shardResults.length; i++) {
        const res = shardResults[i];
        assert.equal(res.status, 0, `dry-run shard ${i} failed: ${res.stderr}`);
        for (const line of res.stdout.split(/\r?\n/)) {
          if (line.startsWith("PKG ")) seen.pkg.push(line.slice(4));
          else if (line.startsWith("SVC ")) seen.svc.push(line.slice(4));
          else if (line.startsWith("LC ")) seen.lc.push(line.slice(3));
          else if (line.startsWith("ST ")) seen.st.push(line.slice(3));
          else if (line.startsWith("TST ")) seen.tst.push(line.slice(4));
          else if (line === "SDK sdk/go") seen.sdk++;
        }
      }
      return seen;
    };

    const dedicatedFailureCases = [
      { label: "first dedicated pkg (replay)", rules: [["/internal/modelgateway/replay", 14]], wantCode: 14 },
      { label: "middle dedicated pkg (eval)", rules: [["/internal/eval", 12]], wantCode: 12 },
      { label: "final dedicated pkg (handler)", rules: [["/internal/http/handler", 11]], wantCode: 11 },
      {
        label: "multiple simultaneous dedicated pkg failures",
        rules: [
          ["/internal/modelgateway/replay", 14],
          ["/internal/eval", 12],
          ["/internal/http/handler", 11],
        ],
        wantCode: 14,
      },
    ];

    const [
      firstPass,
      secondPass,
      runA,
      runB,
      dedicatedRuns,
      runFailLc,
      runFailSt,
      rFailFirst,
      rFailSecond,
    ] = await awaitAllSettledOrThrow([
      runDryPartition(),
      runDryPartition(),
      runWithSharedDBCase("ok-A"),
      runWithSharedDBCase("ok-B"),
      awaitAllSettledOrThrow(dedicatedFailureCases.map((tc) => runWithSharedDBCase(tc.label, tc.rules))),
      runWithSharedDBCase("fail-lc-13", [["./internal/lifecycle", 13]]),
      runWithSharedDBCase("fail-st-15", [["./internal/store", 15]]),
      runWithSharedDBCase("create-fail-1", [], { failCreateOnCall: 1 }),
      runWithSharedDBCase("create-fail-2", [], { failCreateOnCall: 2 }),
    ]);

    assert.deepEqual(firstPass, secondPass, "GO_SHARD_DRY_RUN=1 must be deterministic");
    assert.deepEqual(firstPass.lc.sort(), [
      "TestCustomImageDispatchEvidence",
      "TestLifecycleUnit",
      "TestNodeRecoveryDataGeneration",
    ]);
    assert.deepEqual(firstPass.st.sort(), ["TestMigrationsRoundTrip", "TestStoreUnit"]);
    assert.deepEqual(firstPass.pkg.sort(), [
      "github.com/opengent7/opengent/server/internal/domain",
      "github.com/opengent7/opengent/server/internal/eval",
      "github.com/opengent7/opengent/server/internal/http/handler",
      "github.com/opengent7/opengent/server/internal/modelgateway/replay",
      "github.com/opengent7/opengent/server/internal/pubsub",
      "github.com/opengent7/opengent/server/internal/store/storetest",
    ]);
    assert.equal(firstPass.sdk, 1);

    // 2) Parallel execution with OPENGENT_TEST_DATABASE_URL:
    //    - unique per-invocation prefixes (S2) & exact scoped cleanup
    //    - both internal/pubsub and internal/store/storetest run with OPENGENT_TEST_DATABASE_URL unset (B3)
    assert.equal(runA.res.status, 0, `parallel shard execution A failed: ${runA.res.stderr}`);
    assert.equal(runB.res.status, 0, `parallel shard execution B failed: ${runB.res.stderr}`);

    // Extract unique prefixes and confirm runA != runB and cleanup matches exact created list
    const prefixMatchA = runA.createdTokens[0]?.match(/^(og_s0_[0-9a-f]{8})_/);
    const prefixMatchB = runB.createdTokens[0]?.match(/^(og_s0_[0-9a-f]{8})_/);
    assert.ok(prefixMatchA, `expected unique shard-scoped DB prefix in ${JSON.stringify(runA.createdTokens)}`);
    assert.ok(prefixMatchB, `expected unique shard-scoped DB prefix in ${JSON.stringify(runB.createdTokens)}`);
    const prefixA = prefixMatchA[1];
    const prefixB = prefixMatchB[1];
    assert.notEqual(prefixA, prefixB, "concurrent/repeated invocations must use distinct DB prefixes");

    const expectedDbsA = [
      `${prefixA}_pkgs`,
      `${prefixA}_svc`,
      `${prefixA}_lc`,
      `${prefixA}_store`,
      `${prefixA}_test_0`,
      `${prefixA}_test_1`,
      `${prefixA}_pkg_handler`,
      `${prefixA}_pkg_eval`,
      `${prefixA}_pkg_replay`,
    ].sort();
    assert.deepEqual([...runA.createdTokens].sort(), expectedDbsA);
    assert.deepEqual([...runA.droppedTokens].sort(), expectedDbsA, "EXIT trap must drop exact DBs created by this invocation");

    assert.ok(
      runA.envLines.some((l) => l.includes(`DB=postgres://opengent:opengent@127.0.0.1:5432/${prefixA}_pkgs?sslmode=disable`) && l.includes("/internal/domain")),
      `pkgs phase must receive ${prefixA}_pkgs URL: ${runA.envLines.join("\n")}`,
    );
    assert.ok(
      runA.envLines.some((l) => l.includes(`DB=postgres://opengent:opengent@127.0.0.1:5432/${prefixA}_pkg_eval?sslmode=disable`) && l.includes("/internal/eval")),
      `eval package must receive dedicated ${prefixA}_pkg_eval URL: ${runA.envLines.join("\n")}`,
    );
    assert.ok(
      runA.envLines.some((l) => l.includes(`DB=postgres://opengent:opengent@127.0.0.1:5432/${prefixA}_pkg_handler?sslmode=disable`) && l.includes("/internal/http/handler")),
      `handler package must receive dedicated ${prefixA}_pkg_handler URL: ${runA.envLines.join("\n")}`,
    );
    assert.ok(
      runA.envLines.some((l) => l.includes(`DB=postgres://opengent:opengent@127.0.0.1:5432/${prefixA}_pkg_replay?sslmode=disable`) && l.includes("/internal/modelgateway/replay")),
      `replay package must receive dedicated ${prefixA}_pkg_replay URL: ${runA.envLines.join("\n")}`,
    );
    assert.ok(
      runA.envLines.some((l) => l.includes("DB=UNSET") && l.includes("/internal/pubsub")),
      `pubsub package must run with OPENGENT_TEST_DATABASE_URL unset: ${runA.envLines.join("\n")}`,
    );
    assert.ok(
      runA.envLines.some((l) => l.includes("DB=UNSET") && l.includes("/internal/store/storetest")),
      `storetest package must run with OPENGENT_TEST_DATABASE_URL unset so TestStartPostgresEphemeralSettings is never skipped: ${runA.envLines.join("\n")}`,
    );
    assert.ok(
      runA.envLines.some((l) => l.includes(`DB=postgres://opengent:opengent@127.0.0.1:5432/${prefixA}_svc?sslmode=disable`) && l.includes("./internal/service")),
      `service phase must receive ${prefixA}_svc URL: ${runA.envLines.join("\n")}`,
    );
    assert.ok(
      runA.envLines.some((l) => l.includes(`DB=postgres://opengent:opengent@127.0.0.1:5432/${prefixA}_lc?sslmode=disable`) && l.includes("./internal/lifecycle")),
      `lifecycle phase must receive ${prefixA}_lc URL: ${runA.envLines.join("\n")}`,
    );
    assert.ok(
      runA.envLines.some((l) => l.includes(`DB=postgres://opengent:opengent@127.0.0.1:5432/${prefixA}_store?sslmode=disable`) && l.includes("./internal/store")),
      `store phase must receive ${prefixA}_store URL: ${runA.envLines.join("\n")}`,
    );
    assert.ok(
      runA.envLines.some((l) => l.includes("-tags=integration -c -o") && l.includes("./test")),
      `server/test multi-batch phase must precompile ./test once via go test -c: ${runA.envLines.join("\n")}`,
    );
    assert.ok(
      runA.envLines.some((l) => l.includes(`DB=postgres://opengent:opengent@127.0.0.1:5432/${prefixA}_test_0?sslmode=disable`) && l.includes(`CWD=${join(repoRoot, "server/test")}`) && l.includes("BIN_ARGS=")),
      `server/test sub-batch 0 must receive ${prefixA}_test_0 URL and server/test cwd: ${runA.envLines.join("\n")}`,
    );
    assert.ok(
      runA.envLines.some((l) => l.includes(`DB=postgres://opengent:opengent@127.0.0.1:5432/${prefixA}_test_1?sslmode=disable`) && l.includes(`CWD=${join(repoRoot, "server/test")}`) && l.includes("BIN_ARGS=")),
      `server/test sub-batch 1 must receive ${prefixA}_test_1 URL and server/test cwd: ${runA.envLines.join("\n")}`,
    );

    // 3) B1 failure-injection matrix: failures in first, middle, final, and multiple dedicated packages must NEVER be swallowed
    //    Note: LPT sorts replay (22) -> eval (15) -> handler (8) by weight descending.
    for (let i = 0; i < dedicatedFailureCases.length; i++) {
      const tc = dedicatedFailureCases[i];
      const runFail = dedicatedRuns[i];
      assert.equal(
        runFail.res.status,
        tc.wantCode,
        `${tc.label}: expected exact exit ${tc.wantCode}, got ${runFail.res.status} (${runFail.res.stderr})`,
      );
      // Confirm all 3 dedicated packages were still executed and scoped DB cleanup still ran on failure
      assert.ok(runFail.envLines.some((l) => l.includes("/internal/http/handler")));
      assert.ok(runFail.envLines.some((l) => l.includes("/internal/eval")));
      assert.ok(runFail.envLines.some((l) => l.includes("/internal/modelgateway/replay")));
      assert.deepEqual([...runFail.droppedTokens].sort(), [...runFail.createdTokens].sort());
    }

    // 4) Parallel failure propagation: failing lifecycle (exit 13) and store (exit 15) phases must fail shard with exact exit code
    assert.equal(runFailLc.res.status, 13, `must propagate failing lifecycle phase exit code 13, got ${runFailLc.res.status}: ${runFailLc.res.stderr}`);
    assert.ok(runFailLc.res.stdout.includes("TestForcedFailure_13"), "failing phase output must be preserved");

    assert.equal(runFailSt.res.status, 15, `must propagate failing store phase exit code 15, got ${runFailSt.res.status}: ${runFailSt.res.stderr}`);
    assert.ok(runFailSt.res.stdout.includes("TestForcedFailure_15"), "failing store phase output must be preserved");

    // 5) R2-B1: CREATE DATABASE failure scoping — only DBs whose CREATE succeeded may be dropped on EXIT
    // 5a) First DB creation fails -> 0 DBs dropped
    assert.equal(rFailFirst.res.status, 23, `expected exit 23 when first DB create fails, got ${rFailFirst.res.status}`);
    assert.deepEqual(
      rFailFirst.droppedTokens,
      [],
      "when first CREATE DATABASE fails, 0 DBs must be dropped",
    );

    // 5b) Second DB creation collides -> ONLY first DB dropped (never the colliding 2nd or unattempted 3rd+)
    assert.equal(rFailSecond.res.status, 23, `expected exit 23 when second DB create fails, got ${rFailSecond.res.status}`);
    assert.equal(rFailSecond.createdTokens.length, 1, `expected exactly 1 DB created before 2nd failed, got ${JSON.stringify(rFailSecond.createdTokens)}`);
    assert.deepEqual(
      rFailSecond.droppedTokens,
      rFailSecond.createdTokens,
      "EXIT trap must drop ONLY the first successfully created DB and never the colliding 2nd or unattempted DBs",
    );

    // 6) Batched real-psql create_phase_dbs: single psql call, and on partial failure (2nd CREATE fails),
    //    only the 1st successfully created DB is passed to DROP DATABASE on EXIT.
    const psqlCaseDir = join(work, "case-psql-batch");
    mkdirSync(psqlCaseDir, { recursive: true });
    const psqlLog = join(psqlCaseDir, "psql-calls.log");
    writeFileSync(psqlLog, "");
    const fakePsqlDir = join(psqlCaseDir, "bin");
    mkdirSync(fakePsqlDir, { recursive: true });
    const fakePsql = join(fakePsqlDir, "psql");
    writeFileSync(
      fakePsql,
      `#!/usr/bin/env bash
set -euo pipefail
printf 'CALL: %s\\n' "$*" >> ${JSON.stringify(psqlLog)}
if [ "\${1:-}" != "-X" ]; then
  echo "expected -X as first psql flag to disable startup files" >&2
  exit 91
fi
create_idx=0
prev_was_c=0
for arg in "$@"; do
  if [ "$prev_was_c" -eq 1 ]; then
    prev_was_c=0
    case "$arg" in
      CREATE\\ DATABASE\\ *)
        create_idx=$((create_idx + 1))
        if [ "\${FAKE_PSQL_FAIL_CREATE_IDX:-0}" -eq "$create_idx" ]; then
          echo "ERROR: database already exists" >&2
          exit 3
        fi
        ;;
      SELECT\\ \\'__OG_CREATED_DB__:*)
        token="\${arg#SELECT \\'}"
        token="\${token%\\'}"
        if [ "\${FAKE_PSQL_INJECT_UNRELATED:-0}" = "1" ] && [ "$create_idx" -eq 2 ]; then
          echo "__OG_CREATED_DB__:unrelated_db"
          continue
        fi
        if [ "\${FAKE_PSQL_OMIT_LAST:-0}" = "1" ] && [ "$create_idx" -eq 2 ]; then
          continue
        fi
        echo "$token"
        if [ "\${FAKE_PSQL_DUP_FIRST:-0}" = "1" ] && [ "$create_idx" -eq 1 ]; then
          echo "$token"
        fi
        ;;
    esac
  elif [ "$arg" = "-c" ]; then
    prev_was_c=1
  fi
done
`,
      { mode: 0o755 },
    );
    const psqlEnvLog = join(psqlCaseDir, "env.log");
    writeFileSync(psqlEnvLog, "");
    const psqlGo = makeShardGo(psqlCaseDir, "fake-go-psql", psqlEnvLog, []);

    const rPsqlOk = await spawnAsync("bash", [testShardScript, "1", "0"], {
      cwd: repoRoot,
      env: {
        ...process.env,
        GO_BIN: psqlGo,
        OPENGENT_TEST_DATABASE_URL: baseURL,
        PATH: `${fakePsqlDir}:${process.env.PATH}`,
      },
      encoding: "utf8",
    });
    assert.equal(rPsqlOk.status, 0, `batched psql ok run failed: ${rPsqlOk.stderr}`);
    const okCalls = readFileSync(psqlLog, "utf8").trim().split(/\r?\n/).filter((l) => l.startsWith("CALL: "));
    assert.ok(okCalls.length >= 3, `expected >= 3 psql CALL records, got ${JSON.stringify(okCalls)}`);
    assert.ok(okCalls.every((l) => l.startsWith("CALL: -X ")), `every psql call must pass -X: ${JSON.stringify(okCalls)}`);
    const createCallsOk = okCalls.filter((l) => l.includes("CREATE DATABASE"));
    const dropCallsOk = okCalls.filter((l) => l.includes("DROP DATABASE"));
    assert.equal(createCallsOk.length, 1, `expected single batched CREATE DATABASE psql call, got ${createCallsOk.length}`);
    assert.equal(dropCallsOk.length, 1, `expected single batched DROP DATABASE psql call, got ${dropCallsOk.length}`);

    writeFileSync(psqlLog, "");
    const rPsqlFail2 = await spawnAsync("bash", [testShardScript, "1", "0"], {
      cwd: repoRoot,
      env: {
        ...process.env,
        GO_BIN: psqlGo,
        OPENGENT_TEST_DATABASE_URL: baseURL,
        FAKE_PSQL_FAIL_CREATE_IDX: "2",
        PATH: `${fakePsqlDir}:${process.env.PATH}`,
      },
      encoding: "utf8",
    });
    assert.equal(rPsqlFail2.status, 3, `expected exit 3 when 2nd batched CREATE DATABASE fails, got ${rPsqlFail2.status}`);
    const failCalls = readFileSync(psqlLog, "utf8").trim().split(/\r?\n/).filter(Boolean);
    const dropCallsFail = failCalls.filter((l) => l.includes("DROP DATABASE"));
    assert.equal(dropCallsFail.length, 1, `expected 1 DROP call for 1st DB only, got ${JSON.stringify(dropCallsFail)}`);
    const droppedMatches = [...dropCallsFail[0].matchAll(/DROP DATABASE IF EXISTS "([^"]+)"/g)].map((m) => m[1]);
    assert.equal(droppedMatches.length, 1, `must drop ONLY the 1st created DB on 2nd CREATE failure, got ${JSON.stringify(droppedMatches)}`);
    assert.ok(droppedMatches[0].endsWith("_pkgs"), `expected only first DB (_pkgs) to be dropped, got ${droppedMatches[0]}`);

    // 6b) Unexpected marker, duplicate marker, and missing marker must all fail closed and never drop an unrelated DB.
    for (const tc of [
      { label: "unrelated marker", envKey: "FAKE_PSQL_INJECT_UNRELATED" },
      { label: "duplicate marker", envKey: "FAKE_PSQL_DUP_FIRST" },
      { label: "missing marker", envKey: "FAKE_PSQL_OMIT_LAST" },
    ]) {
      writeFileSync(psqlLog, "");
      const rBad = await spawnAsync("bash", [testShardScript, "1", "0"], {
        cwd: repoRoot,
        env: {
          ...process.env,
          GO_BIN: psqlGo,
          OPENGENT_TEST_DATABASE_URL: baseURL,
          [tc.envKey]: "1",
          PATH: `${fakePsqlDir}:${process.env.PATH}`,
        },
        encoding: "utf8",
      });
      assert.notEqual(rBad.status, 0, `${tc.label} must fail closed`);
      const badDrops = readFileSync(psqlLog, "utf8")
        .trim()
        .split(/\r?\n/)
        .filter((l) => l.includes("DROP DATABASE"))
        .join("\n");
      assert.ok(!badDrops.includes("unrelated_db"), `${tc.label} must NEVER drop unrelated_db: ${badDrops}`);
      const dropped = [...badDrops.matchAll(/DROP DATABASE IF EXISTS "([^"]+)"/g)].map((m) => m[1]);
      assert.equal(dropped.length, 1, `${tc.label} must drop ONLY the verified 1st DB prefix, got ${JSON.stringify(dropped)}`);
      assert.ok(dropped[0].endsWith("_pkgs"), `${tc.label} dropped unexpected DB: ${dropped[0]}`);
    }
  } finally {
    rmSync(work, { recursive: true, force: true });
  }
});

test("scripts/e2e-m1a.sh wait_all_pids propagates background build failures across (13,0), (0,17), (13,17) and succeeds on (0,0)", async () => {
  const e2eScript = readFileSync(join(repoRoot, "scripts/e2e-m1a.sh"), "utf8");
  const fnMatch = e2eScript.match(/wait_all_pids\(\)\s*\{[\s\S]*?\n\}/);
  assert.ok(fnMatch, "wait_all_pids function not found in scripts/e2e-m1a.sh");
  const fnDef = fnMatch[0];

  const cases = [
    { codes: [13, 0], want: 13 },
    { codes: [0, 17], want: 17 },
    { codes: [13, 17], want: 13 },
    { codes: [0, 0], want: 0 },
  ];
  for (const tc of cases) {
    const script = `
set -euo pipefail
${fnDef}
pids=()
(exit ${tc.codes[0]}) & pids+=("$!")
(exit ${tc.codes[1]}) & pids+=("$!")
wait_all_pids "\${pids[@]}"
`;
    const res = await spawnAsync("bash", ["-c", script], { encoding: "utf8" });
    assert.equal(
      res.status,
      tc.want,
      `wait_all_pids(${tc.codes.join(", ")}) expected exit ${tc.want}, got ${res.status} (stderr: ${res.stderr})`,
    );
  }
});

test("ci.yml dorny/paths-filter uses some-with-excludes and e2e-fixtures so e2e skips docs/test/scripts/t3code-only changes while catching all production paths and faket3", () => {
  const ciYaml = readFileSync(join(repoRoot, ".github/workflows/ci.yml"), "utf8");
  assert.match(
    ciYaml,
    /uses:\s*dorny\/paths-filter@v4[\s\S]*?predicate-quantifier:\s*some-with-excludes/,
    "ci.yml changes job must configure dorny/paths-filter@v4 with predicate-quantifier: some-with-excludes",
  );
  assert.match(
    ciYaml,
    /e2e:\s*\$\{\{[^\n]*steps\.filter\.outputs\.e2e\s*==\s*'true'\s*\|\|\s*steps\.filter\.outputs\.e2e-fixtures\s*==\s*'true'/,
    "ci.yml changes.outputs.e2e must OR steps.filter.outputs.e2e and steps.filter.outputs.e2e-fixtures",
  );

  // Extract inline YAML filter block under `filters: |`
  const blockMatch = ciYaml.match(/filters:\s*\|\n((?:[ \t]+.*\n)+)/);
  assert.ok(blockMatch, "could not locate filters block in .github/workflows/ci.yml");
  const lines = blockMatch[1].split("\n");
  const baseIndent = lines[0].match(/^(\s*)/)[1].length;
  const dedented = lines.map((l) => l.slice(baseIndent));

  const anchors = {};
  const parseInlineArray = (raw) =>
    raw
      .slice(1, -1)
      .split(",")
      .map((s) => s.trim().replace(/^["']|["']$/g, ""))
      .filter(Boolean);

  for (const line of dedented) {
    const m = line.match(/^\w+:\s*&(\w+)\s*(\[.*\])$/);
    if (m) anchors[m[1]] = parseInlineArray(m[2]);
  }

  const extractListFilter = (keyName) => {
    const idx = dedented.findIndex((l) => new RegExp(`^${keyName}:\\s*$`).test(l));
    assert.ok(idx >= 0, `${keyName} filter key not found in ci.yml`);
    const patterns = [];
    for (let i = idx + 1; i < dedented.length; i++) {
      const line = dedented[i];
      if (!line.trim()) break;
      if (!/^\s+-/.test(line)) break;
      const item = line.replace(/^\s+-\s*/, "").trim();
      if (item.startsWith("*")) {
        const ref = anchors[item.slice(1)];
        assert.ok(ref, `unknown YAML anchor ${item}`);
        patterns.push(...ref);
      } else {
        patterns.push(item.replace(/^["']|["']$/g, ""));
      }
    }
    assert.ok(patterns.length > 0, `${keyName} filter must have patterns`);
    return patterns;
  };

  const e2ePatterns = extractListFilter("e2e");
  const e2eFixturePatterns = extractListFilter("e2e-fixtures");

  // Compile picomatch-compatible glob regex (dot: true) matching dorny/paths-filter@v4 semantics.
  const globToRegExp = (glob) => {
    let re = "^";
    for (let i = 0; i < glob.length; i++) {
      if (glob.startsWith("**/", i)) {
        re += "(?:.*/)?";
        i += 2;
      } else if (glob.startsWith("**", i)) {
        re += ".*";
        i += 1;
      } else if (glob[i] === "*") {
        re += "[^/]*";
      } else if (glob[i] === "?") {
        re += "[^/]";
      } else {
        re += glob[i].replace(/[.+^${}()|[\]\\]/g, "\\$&");
      }
    }
    return new RegExp(`${re}$`);
  };

  const makeMatcher = (patterns) => {
    const includes = patterns.filter((p) => !p.startsWith("!")).map(globToRegExp);
    const excludes = patterns.filter((p) => p.startsWith("!")).map((p) => globToRegExp(p.slice(1)));
    // Exact PredicateQuantifier.SOME_WITH_EXCLUDES evaluation from dorny/paths-filter@v4 src/filter.ts
    return (filePath) => {
      if (excludes.some((re) => re.test(filePath))) return false;
      return includes.some((re) => re.test(filePath));
    };
  };

  const matchesPrimaryE2E = makeMatcher(e2ePatterns);
  const matchesFixtureE2E = makeMatcher(e2eFixturePatterns);
  const matchesE2E = (filePath) => matchesPrimaryE2E(filePath) || matchesFixtureE2E(filePath);

  const mustNotTrigger = [
    "docs/design/research-sandbox-providers.md",
    "docs/runtime/ops-deploy-compose.md",
    "README.md",
    "server/workflows_test.go",
    "server/internal/service/egress_test.go",
    "server/internal/lifecycle/queue_integration_test.go",
    "server/test/auth_integration_test.go",
    "server/README.md",
    "admin-web/e2e/governance.spec.ts",
    "admin-web/src/pages/DashboardPage.test.tsx",
    "admin-web/src/components/Foo.spec.ts",
    "scripts/check-doc-links.mjs",
    "t3code",
    ".factory/factory.yaml",
  ];
  for (const p of mustNotTrigger) {
    assert.equal(matchesE2E(p), false, `expected e2e filter NOT to match ${p}`);
  }

  const mustTrigger = [
    "server/cmd/server/main.go",
    "server/internal/service/egress.go",
    "server/api/openapi.yaml",
    "server/test/testdata/faket3/main.go",
    "admin-web/src/App.tsx",
    "admin-web/playwright.config.ts",
    "sdk/go/client.go",
    "sdk/typescript/src/index.ts",
    "sdk/python/opengent/client.py",
    "deploy/compose/docker-compose.yml",
    "deploy/docker/Dockerfile",
    "deploy/e2e/runtime-test.Dockerfile",
    "deploy/scripts/install-node.sh",
    "scripts/e2e-m1a.sh",
    "scripts/build-image-binaries.sh",
    "scripts/precompress-static.mjs",
    ".github/workflows/ci.yml",
    "scripts/ci/go-test-shard.sh",
    "Makefile",
    "package.json",
    "pnpm-lock.yaml",
  ];
  for (const p of mustTrigger) {
    assert.equal(matchesE2E(p), true, `expected e2e filter TO match ${p}`);
  }
});

test("go-test-shard.sh shards factoryctl tests at function granularity without drops or duplicates and propagates phase exit codes", async () => {
  const work = mkdtempSync(join(tmpdir(), "og-ci-fc-int-shard-"));
  try {
    const testDir = join(work, "test");
    const svcDir = join(work, "svc");
    const fcDir = join(work, "fc");
    mkdirSync(testDir, { recursive: true });
    mkdirSync(svcDir, { recursive: true });
    mkdirSync(fcDir, { recursive: true });

    writeFileSync(join(testDir, "t_test.go"), 'package test\nimport "testing"\nfunc TestTop(t *testing.T) {}\n');
    writeFileSync(join(svcDir, "s_test.go"), 'package service\nimport "testing"\nfunc TestSvc(t *testing.T) {}\n');
    writeFileSync(
      join(fcDir, "factoryctl_test.go"),
      `package factoryctl
import "testing"
func TestRound28FinalRegressions(t *testing.T) {}
func TestRound29FinalRegressions(t *testing.T) {}
func TestRound27FinalRegressions(t *testing.T) {}
func TestValidateResultReviewContract(t *testing.T) {}
`,
    );

    const okGo = makeFakeGo(
      work,
      "fake-go-fc-ok",
      `
if [ "$1" = "list" ] && [ "$2" = "-tags=integration" ]; then
  printf 'github.com/opengent7/opengent/server/test\\t%s\\tt_test.go\\t\\n' ${JSON.stringify(testDir)}
  printf 'github.com/opengent7/opengent/server/internal/service\\t%s\\ts_test.go\\t\\n' ${JSON.stringify(svcDir)}
  printf 'github.com/opengent7/opengent/server/internal/tools/factoryctl\\t%s\\tfactoryctl_test.go\\t\\n' ${JSON.stringify(fcDir)}
  printf 'github.com/opengent7/opengent/server/internal/domain\\t/tmp/domain\\t\\t\\n'
  exit 0
fi
if [ "$1" = "test" ]; then
  if [[ "$*" == *"./internal/tools/factoryctl"* ]] && [ "\${FAIL_FC:-0}" = "1" ]; then
    echo "simulated factoryctl failure" >&2
    exit 11
  fi
  echo "--- PASS: TestOk (0.01s)"
  exit 0
fi
exit 99
`,
    );

    const seenFc = [];
    const seenPkg = [];
    for (let i = 0; i < 4; i++) {
      const res = await spawnAsync("bash", [testShardScript, "4", String(i)], {
        cwd: repoRoot,
        env: { ...process.env, GO_BIN: okGo, GO_SHARD_DRY_RUN: "1" },
        encoding: "utf8",
      });
      assert.equal(res.status, 0, `shard ${i} failed: ${res.stderr}`);
      for (const line of res.stdout.split(/\r?\n/)) {
        if (line.startsWith("FC ")) seenFc.push(line.slice(3));
        if (line.startsWith("PKG ")) seenPkg.push(line.slice(4));
      }
    }
    assert.deepEqual(seenFc.sort(), [
      "TestRound27FinalRegressions",
      "TestRound28FinalRegressions",
      "TestRound29FinalRegressions",
      "TestValidateResultReviewContract",
    ]);
    assert.deepEqual(seenPkg, ["github.com/opengent7/opengent/server/internal/domain"]);

    const failRes = await spawnAsync("bash", [testShardScript, "1", "0"], {
      cwd: repoRoot,
      env: { ...process.env, GO_BIN: okGo, FAIL_FC: "1" },
      encoding: "utf8",
    });
    assert.equal(failRes.status, 11, `expected factoryctl phase exit code 11, got ${failRes.status}: ${failRes.stderr}`);
  } finally {
    rmSync(work, { recursive: true, force: true });
  }
});

test("go-test-shard.sh server/test intra-shard sub-batching pins runtime-image Docker tests to sub-batch 0, handles single/all-pinned collapse and invalid GO_TEST_SUB_BATCHES, and propagates compile and sub-batch failures", async () => {
  const work = mkdtempSync(join(tmpdir(), "og-ci-subbatch-"));
  try {
    const baseURL = "postgres://opengent:opengent@127.0.0.1:5432/opengent?sslmode=disable";

    // 1) Invalid GO_TEST_SUB_BATCHES must fail closed with exit 2.
    for (const badVal of ["0", "-1", "abc"]) {
      const rBad = await spawnAsync("bash", [testShardScript, "1", "0"], {
        cwd: repoRoot,
        env: { ...process.env, GO_TEST_SUB_BATCHES: badVal, GO_SHARD_DRY_RUN: "1" },
        encoding: "utf8",
      });
      assert.equal(rBad.status, 2, `GO_TEST_SUB_BATCHES=${badVal} must fail with exit 2, got ${rBad.status}`);
    }

    const svcDir = join(work, "svc");
    mkdirSync(svcDir, { recursive: true });
    writeFileSync(join(svcDir, "s_test.go"), 'package service\nimport "testing"\nfunc TestSvc(t *testing.T) {}\n');

    const runScenario = async (name, testSrc, { subBatches = "3", compileFail = 0, failMatch = "", failCode = 0, unsetDB = false } = {}) => {
      const dir = join(work, name);
      const tDir = join(dir, "test");
      mkdirSync(tDir, { recursive: true });
      writeFileSync(join(tDir, "t_test.go"), testSrc);
      const envLog = join(dir, "env.log");
      const createLog = join(dir, "created.log");
      const dropLog = join(dir, "dropped.log");
      writeFileSync(envLog, "");
      writeFileSync(createLog, "");
      writeFileSync(dropLog, "");

      const createBin = makeFakeGo(dir, "create-db", `echo "$2" >> ${JSON.stringify(createLog)}`);
      const dropBin = makeFakeGo(dir, "drop-db", `shift; for d in "$@"; do echo "$d" >> ${JSON.stringify(dropLog)}; done`);
      const fakeGo = makeFakeGo(
        dir,
        "fake-go",
        `
if [ "$1" = "list" ] && [ "$2" = "-tags=integration" ]; then
  printf 'github.com/opengent7/opengent/server/test\\t%s\\tt_test.go\\t\\n' ${JSON.stringify(tDir)}
  printf 'github.com/opengent7/opengent/server/internal/service\\t%s\\ts_test.go\\t\\n' ${JSON.stringify(svcDir)}
  exit 0
fi
if [ "$1" = "test" ]; then
  printf 'GO_TEST DB=%s ARGS=%s\\n' "\${OPENGENT_TEST_DATABASE_URL:-UNSET}" "$*" >> ${JSON.stringify(envLog)}
  if [ "$2" = "-tags=integration" ] && [ "$3" = "-c" ] && [ "$4" = "-o" ]; then
    if [ "${compileFail}" -ne 0 ]; then
      echo "simulated compile failure" >&2
      exit ${compileFail}
    fi
    bin_path="$5"
    cat >"$bin_path" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
printf 'SUB_BIN DB=%s CWD=%s ARGS=%s\\n' "\${OPENGENT_TEST_DATABASE_URL:-UNSET}" "$(pwd)" "$*" >> ${JSON.stringify(envLog)}
if [ -n ${JSON.stringify(failMatch)} ] && [[ "$*" == *${JSON.stringify(failMatch)}* ]]; then
  echo "--- FAIL: ${failMatch} (0.05s)"
  exit ${failCode}
fi
echo "--- PASS: TestBatchPass (0.01s)"
exit 0
STUB
    chmod +x "$bin_path"
    exit 0
  fi
  echo "--- PASS: TestSinglePass (0.01s)"
  exit 0
fi
exit 99
`,
      );
      const env = {
        ...process.env,
        GO_BIN: fakeGo,
        GO_TEST_SUB_BATCHES: subBatches,
        PG_CREATE_DB_CMD: createBin,
        PG_DROP_DB_CMD: dropBin,
      };
      if (unsetDB) {
        delete env.OPENGENT_TEST_DATABASE_URL;
      } else {
        env.OPENGENT_TEST_DATABASE_URL = baseURL;
      }
      const res = await spawnAsync("bash", [testShardScript, "1", "0"], { cwd: repoRoot, env, encoding: "utf8" });
      return {
        res,
        envLines: readFileSync(envLog, "utf8").trim().split(/\r?\n/).filter(Boolean),
        created: readFileSync(createLog, "utf8").trim().split(/\r?\n/).filter(Boolean),
        dropped: readFileSync(dropLog, "utf8").trim().split(/\r?\n/).filter(Boolean),
      };
    };

    // 2) Mixed pinned Docker-image tests + ordinary tests: all pinned tests stay in sub-batch 0, zero drops/dups across 3 batches.
    const mixedSrc = `package test
import "testing"
func TestInstanceSnapshotAndRebuildOnDocker(t *testing.T) {}
func TestInstanceLifecycleOnDocker(t *testing.T) {}
func TestRuntimeProcessesInHardenedContainer(t *testing.T) {}
func TestAlpha(t *testing.T) {}
func TestBeta(t *testing.T) {}
func TestGamma(t *testing.T) {}
func TestDelta(t *testing.T) {}
`;
    const mixed = await runScenario("mixed", mixedSrc);
    assert.equal(mixed.res.status, 0, `mixed sub-batch failed: ${mixed.res.stderr}\n${mixed.res.stdout}`);
    const compileCalls = mixed.envLines.filter((l) => l.includes("GO_TEST") && l.includes("-c -o"));
    assert.equal(compileCalls.length, 1, `expected exactly 1 go test -c compile call, got ${compileCalls.length}`);
    const subBinLines = mixed.envLines.filter((l) => l.startsWith("SUB_BIN "));
    assert.equal(subBinLines.length, 3, `expected 3 sub-batch invocations, got ${subBinLines.length}`);
    const sub0Line = subBinLines.find((l) => l.includes("_test_0?"));
    assert.ok(sub0Line, "missing sub-batch 0 invocation");
    for (const pinned of [
      "TestInstanceSnapshotAndRebuildOnDocker",
      "TestInstanceLifecycleOnDocker",
      "TestRuntimeProcessesInHardenedContainer",
    ]) {
      assert.ok(sub0Line.includes(pinned), `pinned Docker test ${pinned} must run in sub-batch 0: ${sub0Line}`);
      for (const other of subBinLines.filter((l) => l !== sub0Line)) {
        assert.ok(!other.includes(pinned), `pinned Docker test ${pinned} must not appear in another sub-batch: ${other}`);
      }
    }
    const allDispatched = subBinLines
      .flatMap((l) => {
        const m = l.match(/-test\.run=\^\(([^)]+)\)\$/);
        return m ? m[1].split("|") : [];
      })
      .sort();
    assert.deepEqual(allDispatched, [
      "TestAlpha",
      "TestBeta",
      "TestDelta",
      "TestGamma",
      "TestInstanceLifecycleOnDocker",
      "TestInstanceSnapshotAndRebuildOnDocker",
      "TestRuntimeProcessesInHardenedContainer",
    ]);
    assert.deepEqual([...mixed.dropped].sort(), [...mixed.created].sort(), "all created DBs must be dropped");

    // 3) All-pinned shard collapses cleanly to 1 batch (no empty _test_1 DB, no go test -c).
    const allPinnedSrc = `package test
import "testing"
func TestInstanceSnapshotAndRebuildOnDocker(t *testing.T) {}
func TestInstanceLifecycleOnDocker(t *testing.T) {}
`;
    const allPinned = await runScenario("all-pinned", allPinnedSrc);
    assert.equal(allPinned.res.status, 0, `all-pinned collapse failed: ${allPinned.res.stderr}`);
    assert.equal(allPinned.envLines.filter((l) => l.includes("-c -o")).length, 0, "collapsed single batch must not use -c");
    assert.ok(allPinned.created.some((d) => d.endsWith("_test")), `expected single _test DB, got ${JSON.stringify(allPinned.created)}`);
    assert.ok(!allPinned.created.some((d) => /_test_\d+$/.test(d)), `unexpected multi-batch DB in ${JSON.stringify(allPinned.created)}`);

    // 4) GO_TEST_SUB_BATCHES=1 disables splitting.
    const singleBatch = await runScenario("sub-1", mixedSrc, { subBatches: "1" });
    assert.equal(singleBatch.res.status, 0);
    assert.equal(singleBatch.envLines.filter((l) => l.includes("-c -o")).length, 0);
    assert.ok(singleBatch.created.some((d) => d.endsWith("_test")));

    // 5) Unset OPENGENT_TEST_DATABASE_URL disables splitting.
    const noDb = await runScenario("no-db", mixedSrc, { unsetDB: true });
    assert.equal(noDb.res.status, 0);
    assert.equal(noDb.envLines.filter((l) => l.includes("-c -o")).length, 0);
    assert.deepEqual(noDb.created, []);

    // 6) Compile failure propagates exact exit code, runs 0 sub-batches, and still drops DBs.
    const compFail = await runScenario("compile-fail", mixedSrc, { compileFail: 19 });
    assert.equal(compFail.res.status, 19, `expected compile exit code 19, got ${compFail.res.status}`);
    assert.equal(compFail.envLines.filter((l) => l.startsWith("SUB_BIN ")).length, 0, "must not launch sub-batches on compile failure");
    assert.deepEqual([...compFail.dropped].sort(), [...compFail.created].sort());

    // 7) Sub-batch failure propagates exact exit code, awaits remaining sub-batches, preserves output, and cleans DBs.
    const subFail = await runScenario("sub-fail", mixedSrc, { failMatch: "TestGamma", failCode: 21 });
    assert.equal(subFail.res.status, 21, `expected sub-batch exit code 21, got ${subFail.res.status}`);
    assert.equal(subFail.envLines.filter((l) => l.startsWith("SUB_BIN ")).length, 3, "all sub-batches must complete even when one fails");
    assert.ok(subFail.res.stdout.includes("--- FAIL: TestGamma"), "failing sub-batch output must be preserved");
    assert.deepEqual([...subFail.dropped].sort(), [...subFail.created].sort());

    // 8) Drift guard: every real server/test function that calls buildRuntimeTestImage must be pinned in go-test-shard.sh.
    const shardSrc = readFileSync(testShardScript, "utf8");
    const pinnedInScript = new Set([...shardSrc.matchAll(/pinned\["([^"]+)"\]\s*=\s*1/g)].map((m) => m[1]));
    const realTestDir = join(repoRoot, "server/test");
    const realCallers = [];
    for (const file of readdirSync(realTestDir).filter((f) => f.endsWith("_test.go"))) {
      const src = readFileSync(join(realTestDir, file), "utf8");
      if (!src.includes("buildRuntimeTestImage(")) continue;
      // Find each top-level Test* function body containing buildRuntimeTestImage(
      const fnMatches = [...src.matchAll(/^func (Test\w+)\s*\(/gm)];
      for (let i = 0; i < fnMatches.length; i++) {
        const start = fnMatches[i].index;
        const end = i + 1 < fnMatches.length ? fnMatches[i + 1].index : src.length;
        const slice = src.slice(start, end);
        if (slice.includes("buildRuntimeTestImage(")) {
          realCallers.push(fnMatches[i][1]);
        }
      }
    }
    assert.ok(realCallers.length >= 8, `expected >= 8 real buildRuntimeTestImage callers in server/test, found ${realCallers.length}`);
    for (const fnName of realCallers) {
      assert.ok(
        pinnedInScript.has(fnName),
        `server/test function ${fnName} calls buildRuntimeTestImage() and must be pinned to sub-batch 0 in scripts/ci/go-test-shard.sh`,
      );
    }
  } finally {
    rmSync(work, { recursive: true, force: true });
  }
});

test("go-affected-pkgs.mjs boundary matrix: transitive closure, 1-hop lint, embedded assets, SDK, and fail-closed ALL triggers", async () => {
  const affectedScript = join(repoRoot, "scripts/ci/go-affected-pkgs.mjs");
  const work = mkdtempSync(join(tmpdir(), "og-affected-pkgs-"));
  try {
    const fakeRepo = join(work, "repo");
    const srv = join(fakeRepo, "server");
    const graphPath = join(work, "graph.tsv");
    // Dependency chain: pkgA <- pkgB (Imports) <- pkgC (TestImports) <- pkgD (XTestImports); pkgLeaf independent
    const mod = "github.com/opengent7/opengent/server";
    const rows = [
      `${mod}\t${srv}\t\t\t`,
      `${mod}/internal/a\t${join(srv, "internal/a")}\t\t\t`,
      `${mod}/internal/b\t${join(srv, "internal/b")}\t${mod}/internal/a\t\t`,
      `${mod}/internal/c\t${join(srv, "internal/c")}\t\t${mod}/internal/b\t`,
      `${mod}/internal/d\t${join(srv, "internal/d")}\t\t\t${mod}/internal/c`,
      `${mod}/internal/store\t${join(srv, "internal/store")}\t\t\t`,
      `${mod}/internal/leaf\t${join(srv, "internal/leaf")}\t\t\t`,
    ];
    writeFileSync(graphPath, rows.join("\n") + "\n");

    const runCase = async (mode, files) => {
      const cf = join(work, `changed-${Math.random().toString(36).slice(2)}.txt`);
      writeFileSync(cf, files.join("\n") + (files.length ? "\n" : ""));
      const res = await spawnAsync(
        "node",
        [affectedScript, "--mode", mode, "--pkg-graph", graphPath, "--repo", fakeRepo, "--changed-files-file", cf],
        { cwd: repoRoot, encoding: "utf8" },
      );
      assert.equal(res.status, 0, `mode=${mode} files=${JSON.stringify(files)} failed: ${res.stderr}`);
      return res.stdout.trim().split(/\r?\n/).filter(Boolean);
    };

    // 1) Transitive closure in race/test vs 1-hop relative paths in lint.
    assert.deepEqual(await runCase("race", ["server/internal/a/foo.go"]), [
      `${mod}/internal/a`,
      `${mod}/internal/b`,
      `${mod}/internal/c`,
      `${mod}/internal/d`,
    ]);
    assert.deepEqual(await runCase("test", ["server/internal/b/bar.go"]), [
      `${mod}/internal/b`,
      `${mod}/internal/c`,
      `${mod}/internal/d`,
    ]);
    assert.deepEqual(await runCase("lint", ["server/internal/a/foo.go"]), ["./internal/a", "./internal/b"]);

    // 2) Embedded non-Go asset under package subdirectory maps to nearest enclosing Go package.
    assert.deepEqual(await runCase("race", ["server/internal/store/migrations/001.sql"]), [`${mod}/internal/store`]);
    assert.deepEqual(await runCase("lint", ["server/internal/store/migrations/001.sql"]), ["./internal/store"]);

    // 3) Leaf package, SDK-only, and non-Go files.
    assert.deepEqual(await runCase("race", ["server/internal/leaf/x.go"]), [`${mod}/internal/leaf`]);
    assert.deepEqual(await runCase("race", ["sdk/go/client.go"]), ["SDK"]);
    assert.deepEqual(await runCase("lint", ["sdk/go/client.go"]), ["SDK"]);
    assert.deepEqual(await runCase("race", ["admin-web/src/App.tsx", "docs/README.md", "server/README.md"]), []);

    // 4) Global triggers & deleted/unindexed Go files fail closed to ALL.
    for (const globalFile of [
      "server/go.mod",
      "server/go.sum",
      "sdk/go/go.mod",
      "Makefile",
      ".github/workflows/ci.yml",
      "scripts/ci/go-race-shard.sh",
      "runtime/bin/og-init",
      "server/api/openapi.yaml",
      "server/proto/tunnel/v1/tunnel.proto",
      "server/internal/deleted_pkg/gone.go",
    ]) {
      assert.deepEqual(await runCase("race", [globalFile]), ["ALL"], `${globalFile} must trigger ALL in race mode`);
    }
    assert.deepEqual(await runCase("lint", ["server/.golangci.yml"]), ["ALL"], ".golangci.yml must trigger ALL in lint mode");
    assert.deepEqual(await runCase("race", ["server/.golangci.yml"]), [`${mod}`], ".golangci.yml maps to root pkg in race mode");

    // 5) Missing git base fails closed to ALL.
    const badBase = await spawnAsync(
      "node",
      [affectedScript, "--mode", "race", "--pkg-graph", graphPath, "--repo", fakeRepo, "--base", "deadbeefdeadbeef"],
      { cwd: repoRoot, encoding: "utf8" },
    );
    assert.equal(badBase.status, 0);
    assert.equal(badBase.stdout.trim(), "ALL");
  } finally {
    rmSync(work, { recursive: true, force: true });
  }
});

test("go-race-shard.sh and go-test-shard.sh support PR incremental scoping, pr-fast heavy filtering, and 8-vCPU adaptive parallelism", async () => {
  const work = mkdtempSync(join(tmpdir(), "og-pr-tier-"));
  try {
    const tDir = join(work, "test");
    const svcDir = join(work, "svc");
    const leafDir = join(work, "leaf");
    mkdirSync(tDir, { recursive: true });
    mkdirSync(svcDir, { recursive: true });
    mkdirSync(leafDir, { recursive: true });
    writeFileSync(
      join(tDir, "t_test.go"),
      `package test
import "testing"
func TestInstanceSnapshotAndRebuildOnDocker(t *testing.T) {}
func TestCustomImageBuildOnKubernetesBuilder(t *testing.T) {}
func TestFastOne(t *testing.T) {}
func TestFastTwo(t *testing.T) {}
`,
    );
    writeFileSync(join(svcDir, "s_test.go"), `package service\nimport "testing"\nfunc TestSvcFast(t *testing.T) {}\n`);
    writeFileSync(join(leafDir, "l_test.go"), `package leaf\nimport "testing"\nfunc TestLeafFast(t *testing.T) {}\n`);

    const fakeRepo = join(work, "repo");
    const srv = join(fakeRepo, "server");
    const realTDir = join(srv, "test");
    const realSvcDir = join(srv, "internal/service");
    const realLeafDir = join(srv, "internal/leaf");
    mkdirSync(realTDir, { recursive: true });
    mkdirSync(realSvcDir, { recursive: true });
    mkdirSync(realLeafDir, { recursive: true });
    writeFileSync(
      join(realTDir, "t_test.go"),
      `package test
import "testing"
func TestInstanceSnapshotAndRebuildOnDocker(t *testing.T) {}
func TestCustomImageBuildOnKubernetesBuilder(t *testing.T) {}
func TestFastOne(t *testing.T) {}
func TestFastTwo(t *testing.T) {}
`,
    );
    writeFileSync(join(realSvcDir, "s_test.go"), `package service\nimport "testing"\nfunc TestSvcFast(t *testing.T) {}\n`);
    writeFileSync(join(realLeafDir, "l_test.go"), `package leaf\nimport "testing"\nfunc TestLeafFast(t *testing.T) {}\n`);

    const fakeGo = makeFakeGo(
      work,
      "fake-go",
      `
if [ "$1" = "list" ]; then
  printf 'github.com/opengent7/opengent/server/test\\t%s\\tt_test.go\\t\\tgithub.com/opengent7/opengent/server/internal/service\\t\\t\\n' ${JSON.stringify(join(repoRoot, "server/test"))}
  printf 'github.com/opengent7/opengent/server/internal/service\\t%s\\ts_test.go\\t\\t\\t\\t\\n' ${JSON.stringify(join(repoRoot, "server/internal/service"))}
  printf 'github.com/opengent7/opengent/server/internal/leaf\\t%s\\tl_test.go\\t\\t\\t\\t\\n' ${JSON.stringify(join(repoRoot, "server/internal/leaf"))}
  exit 0
fi
exit 0
`,
    );

    // 1) Invalid GO_TEST_SCOPE and GO_SHARD_CPUS fail closed with exit 2.
    const badScope = await spawnAsync("bash", [testShardScript, "1", "0"], {
      cwd: repoRoot,
      env: { ...process.env, GO_TEST_SCOPE: "bogus" },
      encoding: "utf8",
    });
    assert.equal(badScope.status, 2);
    const badCpus = await spawnAsync("bash", [raceShardScript, "1", "0"], {
      cwd: repoRoot,
      env: { ...process.env, GO_SHARD_CPUS: "0" },
      encoding: "utf8",
    });
    assert.equal(badCpus.status, 2);

    // 2) go-race-shard.sh with GO_RACE_CHANGED_FILES_FILE scopes strictly to affected pkgs & skips untouched sdk/go and service.
    const changedLeaf = join(work, "changed-leaf.txt");
    writeFileSync(changedLeaf, "server/internal/leaf/l_test.go\n");
    const rLeaf = await spawnAsync("bash", [raceShardScript, "1", "0"], {
      cwd: repoRoot,
      env: { ...process.env, GO_BIN: fakeGo, GO_SHARD_DRY_RUN: "1", GO_RACE_CHANGED_FILES_FILE: changedLeaf },
      encoding: "utf8",
    });
    assert.equal(rLeaf.status, 0, `race leaf failed: ${rLeaf.stderr}`);
    assert.ok(rLeaf.stdout.includes("PKG github.com/opengent7/opengent/server/internal/leaf"));
    assert.ok(!rLeaf.stdout.includes("PKG github.com/opengent7/opengent/server/internal/service"));
    assert.ok(!rLeaf.stdout.includes("\nSVC "), `unaffected service must not emit SVC records: ${rLeaf.stdout}`);
    assert.ok(!rLeaf.stdout.includes("SDK sdk/go"));

    // 2b) Affected internal/service emits SVC records partitioned across shards with zero drops/dups.
    const changedSvc = join(work, "changed-svc.txt");
    writeFileSync(changedSvc, "server/internal/service/s_test.go\n");
    const fakeSvcAffectedGo = makeFakeGo(
      work,
      "fake-svc-affected-go",
      `
if [ "$1" = "list" ]; then
  printf 'github.com/opengent7/opengent/server/internal/service\\t%s\\ts_test.go\\t\\t\\t\\t\\n' ${JSON.stringify(svcDir)}
  printf 'github.com/opengent7/opengent/server/internal/leaf\\t%s\\tl_test.go\\t\\t\\t\\t\\n' ${JSON.stringify(leafDir)}
  exit 0
fi
exit 0
`,
    );
    const svcAffectedRun = await spawnAsync("bash", [raceShardScript, "2", "0"], {
      cwd: repoRoot,
      env: { ...process.env, GO_BIN: fakeSvcAffectedGo, GO_SHARD_DRY_RUN: "1", GO_RACE_CHANGED_FILES_FILE: changedSvc },
      encoding: "utf8",
    });
    const svcAffectedRun1 = await spawnAsync("bash", [raceShardScript, "2", "1"], {
      cwd: repoRoot,
      env: { ...process.env, GO_BIN: fakeSvcAffectedGo, GO_SHARD_DRY_RUN: "1", GO_RACE_CHANGED_FILES_FILE: changedSvc },
      encoding: "utf8",
    });
    assert.equal(svcAffectedRun.status, 0, svcAffectedRun.stderr);
    assert.equal(svcAffectedRun1.status, 0, svcAffectedRun1.stderr);
    const combinedSvc = `${svcAffectedRun.stdout}\n${svcAffectedRun1.stdout}`
      .split(/\r?\n/)
      .filter((l) => l.startsWith("SVC "))
      .map((l) => l.slice(4));
    assert.deepEqual(combinedSvc, ["TestSvcFast"]);

    // 3) go-race-shard.sh with 0 affected Go pkgs exits 0 cleanly.
    const changedDocs = join(work, "changed-docs.txt");
    writeFileSync(changedDocs, "docs/README.md\n");
    const rZero = await spawnAsync("bash", [raceShardScript, "1", "0"], {
      cwd: repoRoot,
      env: { ...process.env, GO_BIN: fakeGo, GO_SHARD_DRY_RUN: "1", GO_RACE_CHANGED_FILES_FILE: changedDocs },
      encoding: "utf8",
    });
    assert.equal(rZero.status, 0, `race zero failed: ${rZero.stderr}`);
    assert.ok(rZero.stdout.includes("0 affected packages (skipped)"));

    // 4) go-test-shard.sh pr-fast skips heavy infrastructure tests while retaining fast tests, and full mode keeps all.
    const heavyFakeGo = makeFakeGo(
      work,
      "heavy-fake-go",
      `
if [ "$1" = "list" ]; then
  printf 'github.com/opengent7/opengent/server/test\\t%s\\tt_test.go\\t\\t\\t\\t\\n' ${JSON.stringify(tDir)}
  printf 'github.com/opengent7/opengent/server/internal/service\\t%s\\ts_test.go\\t\\t\\t\\t\\n' ${JSON.stringify(svcDir)}
  exit 0
fi
exit 0
`,
    );
    const tFast = await spawnAsync("bash", [testShardScript, "1", "0"], {
      cwd: repoRoot,
      env: { ...process.env, GO_BIN: heavyFakeGo, GO_SHARD_DRY_RUN: "1", GO_TEST_SCOPE: "pr-fast" },
      encoding: "utf8",
    });
    assert.equal(tFast.status, 0, `pr-fast failed: ${tFast.stderr}`);
    assert.ok(tFast.stdout.includes("TST TestFastOne") && tFast.stdout.includes("TST TestFastTwo"));
    assert.ok(!tFast.stdout.includes("TestInstanceSnapshotAndRebuildOnDocker"), "pr-fast must skip Docker snapshot test");
    assert.ok(!tFast.stdout.includes("TestCustomImageBuildOnKubernetesBuilder"), "pr-fast must skip K8s builder test");

    const tFull = await spawnAsync("bash", [testShardScript, "1", "0"], {
      cwd: repoRoot,
      env: { ...process.env, GO_BIN: heavyFakeGo, GO_SHARD_DRY_RUN: "1", GO_TEST_SCOPE: "full" },
      encoding: "utf8",
    });
    assert.equal(tFull.status, 0, `full failed: ${tFull.stderr}`);
    assert.ok(tFull.stdout.includes("TST TestInstanceSnapshotAndRebuildOnDocker"));
    assert.ok(tFull.stdout.includes("TST TestCustomImageBuildOnKubernetesBuilder"));

    // 5) pr-fast with ONLY heavy tests in server/test must NOT fall through and execute server/test as a whole package.
    const onlyHeavyDir = join(work, "only-heavy");
    mkdirSync(onlyHeavyDir, { recursive: true });
    writeFileSync(
      join(onlyHeavyDir, "h_test.go"),
      `package test\nimport "testing"\nfunc TestInstanceSnapshotAndRebuildOnDocker(t *testing.T) {}\n`,
    );
    const onlyHeavyGo = makeFakeGo(
      work,
      "only-heavy-go",
      `
if [ "$1" = "list" ]; then
  printf 'github.com/opengent7/opengent/server/test\\t%s\\th_test.go\\t\\t\\t\\t\\n' ${JSON.stringify(onlyHeavyDir)}
  printf 'github.com/opengent7/opengent/server/internal/service\\t%s\\ts_test.go\\t\\t\\t\\t\\n' ${JSON.stringify(svcDir)}
  exit 0
fi
exit 0
`,
    );
    const tOnlyHeavy = await spawnAsync("bash", [testShardScript, "1", "0"], {
      cwd: repoRoot,
      env: { ...process.env, GO_BIN: onlyHeavyGo, GO_SHARD_DRY_RUN: "1", GO_TEST_SCOPE: "pr-fast" },
      encoding: "utf8",
    });
    assert.equal(tOnlyHeavy.status, 0, `pr-fast all-heavy failed: ${tOnlyHeavy.stderr}`);
    assert.ok(!tOnlyHeavy.stdout.includes("PKG github.com/opengent7/opengent/server/test"), "must not fall through to whole server/test pkg");
    assert.ok(tOnlyHeavy.stdout.includes("SVC TestSvcFast"));
  } finally {
    rmSync(work, { recursive: true, force: true });
  }
});

test("web-shard.mjs parses unit/e2e lists, balances real admin-web suites with zero drops/dups, groups substring collisions, and anchors Playwright regex", async () => {
  const unitRaw = [
    "note: You are running `vp test` as a Vite+ built-in command.",
    "[node] src/compilerBailouts.test.ts",
    "[jsdom] src/api/errors.test.ts",
    "[jsdom] src/api/errors.test.ts",
    "",
  ].join("\n");
  assert.deepEqual(parseFileList(unitRaw, "unit"), [
    "src/api/errors.test.ts",
    "src/compilerBailouts.test.ts",
  ]);

  const e2eRaw = [
    "Listing tests:",
    "  [chromium] › a11y.spec.ts:59:7 › WCAG AA (light) › login",
    "  [chromium] › a11y.spec.ts:59:7 › WCAG AA (light) › dashboard",
    "  [chromium] › nested/sub.spec.ts:10:3 › nested",
    "Total: 3 tests in 2 files",
  ].join("\n");
  assert.deepEqual(parseFileList(e2eRaw, "e2e"), [
    "e2e/a11y.spec.ts",
    "e2e/nested/sub.spec.ts",
  ]);

  // Real admin-web E2E specs: disjoint full cover across 8 shards, balanced tightly after splitting a11y light/dark.
  const adminWebRoot = join(repoRoot, "admin-web");
  const e2eFiles = discoverFiles(adminWebRoot, "e2e");
  assert.ok(e2eFiles.length >= 30, `expected >= 30 e2e specs, got ${e2eFiles.length}`);
  assert.ok(e2eFiles.includes("e2e/a11y.spec.ts") && e2eFiles.includes("e2e/a11y-dark.spec.ts"));
  const e2eBuckets = assignShards(e2eFiles, 8, WEB_E2E_DURATIONS, 15.0);
  const e2eAssigned = e2eBuckets.flatMap((b) => b.files).sort();
  assert.deepEqual(e2eAssigned, e2eFiles);
  const e2eLoads = e2eBuckets.map((b) => b.load);
  assert.ok(Math.max(...e2eLoads) - Math.min(...e2eLoads) < 20, `e2e shards imbalanced: ${e2eLoads}`);

  // Real admin-web unit tests: disjoint full cover across 6 shards, balanced tightly.
  const unitFiles = discoverFiles(adminWebRoot, "unit");
  assert.ok(unitFiles.length >= 250, `expected >= 250 unit test files, got ${unitFiles.length}`);
  const unitBuckets = assignShards(unitFiles, 6, WEB_UNIT_DURATIONS, 1.3, { groupSubstrings: true });
  const unitAssigned = unitBuckets.flatMap((b) => b.files).sort();
  assert.deepEqual(unitAssigned, unitFiles);
  const unitLoads = unitBuckets.map((b) => b.load);
  assert.ok(Math.max(...unitLoads) - Math.min(...unitLoads) < 10, `unit shards imbalanced: ${unitLoads}`);

  // Substring-colliding unit paths stay in the same shard so Vitest filters cannot double-run across shards.
  const colliding = ["src/a/foo.test.ts", "src/a/foo.test.tsx", "src/b/bar.test.ts"];
  const colBuckets = assignShards(colliding, 2, { "src/a/foo.test.ts": 10, "src/a/foo.test.tsx": 10, "src/b/bar.test.ts": 1 }, 1, {
    groupSubstrings: true,
  });
  const shardOfTs = colBuckets.findIndex((b) => b.files.includes("src/a/foo.test.ts"));
  const shardOfTsx = colBuckets.findIndex((b) => b.files.includes("src/a/foo.test.tsx"));
  assert.equal(shardOfTs, shardOfTsx);

  // Anchored Playwright regex prevents prefix/suffix collisions.
  const rx = new RegExp(escapePlaywrightFileRegex("e2e/model-gateway.spec.ts"));
  assert.ok(rx.test("/repo/admin-web/e2e/model-gateway.spec.ts"));
  assert.ok(rx.test("e2e/model-gateway.spec.ts"));
  assert.ok(!rx.test("/repo/admin-web/e2e/model-gateway-switches.spec.ts"));
  assert.ok(!rx.test("/repo/admin-web/e2e/nested/model-gateway.spec.ts"));

  // Empty stdin fails closed (exit 1).
  const webShardScript = join(repoRoot, "scripts/ci/web-shard.mjs");
  const work = mkdtempSync(join(tmpdir(), "og-web-shard-"));
  try {
    const emptyFile = join(work, "empty.txt");
    writeFileSync(emptyFile, "note: only banner\n");
    const rEmpty = await spawnAsync(process.execPath, [
      webShardScript,
      "--mode",
      "unit",
      "--files-from",
      emptyFile,
      "--shard",
      "1",
      "--total",
      "4",
    ]);
    assert.notEqual(rEmpty.status, 0, "empty unit discovery must fail closed");
  } finally {
    rmSync(work, { recursive: true, force: true });
  }
});

test("wait-workflow-artifact.mjs handles polling, pagination, 302 auth stripping, fail-fast, re-runs, and zip safety", async () => {
  assert.equal(parseNextLink(null), null);
  assert.equal(
    parseNextLink('<https://api.github.com/items?page=2>; rel="next", <https://api.github.com/items?page=5>; rel="last"'),
    "https://api.github.com/items?page=2",
  );
  assert.equal(parseNextLink('<https://api.github.com/items?page=1>; rel="prev"'), null);

  const makeRes = (status, body, headers = {}) => {
    const h = new Map(Object.entries(headers).map(([k, v]) => [k.toLowerCase(), v]));
    return {
      ok: status >= 200 && status < 300,
      status,
      headers: { get: (k) => h.get(k.toLowerCase()) ?? null },
      json: async () => body,
      text: async () => (typeof body === "string" ? body : JSON.stringify(body)),
      arrayBuffer: async () => (Buffer.isBuffer(body) ? body : Buffer.from(String(body))),
    };
  };

  // 1) Normal run: paginated jobs + queued->completed + artifact lag + 302 redirect strips Authorization.
  const work = mkdtempSync(join(tmpdir(), "og-wait-art-"));
  try {
    let poll = 0;
    let artPoll = 0;
    const seenAuth = [];
    const destDir = join(work, "dist-ok");
    const fetchMock = async (url, init = {}) => {
      seenAuth.push({ url, auth: init.headers?.Authorization ?? null });
      if (url.includes("/attempts/1/jobs?per_page=100") && !url.includes("page=2")) {
        poll++;
        return makeRes(
          200,
          { jobs: [{ id: 1, name: "other-job", status: "completed", conclusion: "success" }] },
          { link: '<https://api.github.com/repos/o/r/actions/runs/99/attempts/1/jobs?per_page=100&page=2>; rel="next"' },
        );
      }
      if (url.includes("page=2")) {
        return makeRes(200, {
          jobs: [
            poll === 1
              ? { id: 2, name: "web-build", status: "in_progress", conclusion: null, run_attempt: 1 }
              : { id: 2, name: "web-build", status: "completed", conclusion: "success", run_attempt: 1 },
          ],
        });
      }
      if (url.includes("/artifacts?")) {
        artPoll++;
        return makeRes(200, {
          artifacts:
            artPoll === 1
              ? []
              : [
                  {
                    id: 500,
                    name: "admin-web-dist",
                    expired: false,
                    created_at: "2026-12-31T10:00:00Z",
                    archive_download_url: "https://api.github.com/repos/o/r/actions/artifacts/500/zip",
                  },
                ],
        });
      }
      if (url === "https://api.github.com/repos/o/r/actions/artifacts/500/zip") {
        return makeRes(302, "", { location: "https://blob.storage.example/signed-zip?sig=abc" });
      }
      if (url === "https://blob.storage.example/signed-zip?sig=abc") {
        return makeRes(200, Buffer.from("PK-fake-zip-bytes"));
      }
      throw new Error(`unexpected url: ${url}`);
    };

    let now = 1_000_000;
    const res = await waitForWorkflowArtifact({
      repo: "o/r",
      runId: "99",
      runAttempt: 1,
      jobName: "web-build",
      artifactName: "admin-web-dist",
      destDir,
      requireFile: "index.html",
      token: "ghs_secret_token",
      pollMs: 10,
      timeoutMs: 5_000,
      fetchImpl: fetchMock,
      sleepImpl: async (ms) => {
        now += ms;
      },
      nowImpl: () => now,
      extractImpl: (_zip, dest) => {
        mkdirSync(dest, { recursive: true });
        writeFileSync(join(dest, "index.html"), "<!doctype html>ok");
      },
      logImpl: () => {},
    });
    assert.equal(res.artifactId, 500);
    assert.equal(res.carriedOver, false);
    const storageReq = seenAuth.find((r) => r.url.startsWith("https://blob.storage.example/"));
    assert.ok(storageReq, "expected fetch to redirected storage URL");
    assert.equal(storageReq.auth, null, "Authorization header must NEVER be forwarded to redirect storage target");

    // 2) Fail-fast on failure/cancelled/skipped upstream conclusions.
    for (const conclusion of ["failure", "cancelled", "timed_out", "skipped"]) {
      await assert.rejects(
        () =>
          waitForWorkflowArtifact({
            repo: "o/r",
            runId: "99",
            runAttempt: 1,
            jobName: "web-build",
            artifactName: "admin-web-dist",
            destDir: join(work, `dist-${conclusion}`),
            token: "tok",
            pollMs: 10,
            timeoutMs: 5_000,
            fetchImpl: async () =>
              makeRes(200, { jobs: [{ id: 2, name: "web-build", status: "completed", conclusion }] }),
            sleepImpl: async () => {},
            logImpl: () => {},
          }),
        new RegExp(`conclusion "${conclusion}"`),
      );
    }

    // 3) Re-run failed jobs (attempt 2): web-build omitted from attempt 2, carried over from attempt 1 via filter=latest.
    const carriedRes = await waitForWorkflowArtifact({
      repo: "o/r",
      runId: "99",
      runAttempt: 2,
      jobName: "web-build",
      artifactName: "admin-web-dist",
      destDir: join(work, "dist-carried"),
      requireFile: "index.html",
      token: "tok",
      pollMs: 10,
      timeoutMs: 5_000,
      fetchImpl: async (url) => {
        if (url.includes("/attempts/2/jobs")) return makeRes(200, { jobs: [{ id: 9, name: "web-e2e (1)", status: "in_progress" }] });
        if (url.includes("/jobs?filter=latest")) {
          return makeRes(200, { jobs: [{ id: 2, name: "web-build", status: "completed", conclusion: "success", run_attempt: 1 }] });
        }
        if (url.includes("/artifacts?")) {
          return makeRes(200, {
            artifacts: [{ id: 400, name: "admin-web-dist", expired: false, created_at: "2026-12-31T09:00:00Z", archive_download_url: "https://api.github.com/zip/400" }],
          });
        }
        return makeRes(200, Buffer.from("zip-bytes"));
      },
      sleepImpl: async () => {},
      extractImpl: (_zip, dest) => {
        mkdirSync(dest, { recursive: true });
        writeFileSync(join(dest, "index.html"), "ok");
      },
      logImpl: () => {},
    });
    assert.equal(carriedRes.artifactId, 400);
    assert.equal(carriedRes.carriedOver, true);

    // 4) Re-run all jobs (attempt 2): stale attempt-1 artifact is rejected until fresh attempt-2 artifact appears.
    assert.equal(
      selectLatestArtifact(
        [
          { id: 400, name: "admin-web-dist", expired: false, created_at: "2026-12-31T09:00:00Z" },
          { id: 401, name: "admin-web-dist", expired: true, created_at: "2026-12-31T10:05:00Z" },
        ],
        "admin-web-dist",
        { minTimestampMs: Date.parse("2026-12-31T10:00:00Z") },
      ),
      null,
    );
    assert.equal(
      selectLatestArtifact(
        [
          { id: 400, name: "admin-web-dist", expired: false, created_at: "2026-12-31T09:00:00Z" },
          { id: 402, name: "admin-web-dist", expired: false, created_at: "2026-12-31T10:05:00Z" },
        ],
        "admin-web-dist",
        { minTimestampMs: Date.parse("2026-12-31T10:00:00Z") },
      )?.id,
      402,
    );

    // 5) Real zip extraction rejects zip-slip entries, symlinks, special files, and extracts clean archives.
    const zipOk = join(work, "ok.zip");
    const zipEvil = join(work, "evil.zip");
    const zipSymlink = join(work, "symlink.zip");
    const zipAbs = join(work, "abs.zip");
    const pyScript = `
import stat, sys, zipfile
with zipfile.ZipFile(sys.argv[1], "w") as z:
    z.writestr("index.html", "hello")
    z.writestr("assets/app.js", "console.log(1);")
with zipfile.ZipFile(sys.argv[2], "w") as z:
    z.writestr("../escape.txt", "boom")
with zipfile.ZipFile(sys.argv[3], "w") as z:
    zi = zipfile.ZipInfo("link-out")
    zi.create_system = 3
    zi.external_attr = (stat.S_IFLNK | 0o777) << 16
    z.writestr(zi, "/etc/passwd")
    z.writestr("link-out/pwn", "boom")
with zipfile.ZipFile(sys.argv[4], "w") as z:
    z.writestr("/tmp/abs.txt", "boom")
`;
    const pyRes = await spawnAsync("python3", ["-c", pyScript, zipOk, zipEvil, zipSymlink, zipAbs]);
    assert.equal(pyRes.status, 0, pyRes.stderr);
    const outOk = join(work, "unzipped-ok");
    extractZipSafely(zipOk, outOk);
    assert.equal(readFileSync(join(outOk, "index.html"), "utf8"), "hello");
    assert.equal(readFileSync(join(outOk, "assets/app.js"), "utf8"), "console.log(1);");
    assert.throws(() => extractZipSafely(zipEvil, join(work, "unzipped-evil")), /unsafe zip entry/);
    assert.throws(() => extractZipSafely(zipSymlink, join(work, "unzipped-symlink")), /symlink zip entry/);
    assert.throws(() => extractZipSafely(zipAbs, join(work, "unzipped-abs")), /unsafe zip entry/);

    // 6) Early handoff via --ready-step succeeds while upstream job is still saving cache/post-cleanup,
    //    and fails fast if any prior step already failed while job is still in_progress.
    const earlyRes = await waitForWorkflowArtifact({
      repo: "o/r",
      runId: "99",
      runAttempt: 1,
      jobName: "web-build",
      readyStep: "upload admin-web-dist",
      artifactName: "admin-web-dist",
      destDir: join(work, "dist-early"),
      requireFile: "index.html",
      token: "tok",
      pollMs: 10,
      timeoutMs: 5_000,
      fetchImpl: async (url) => {
        if (url.includes("/attempts/1/jobs")) {
          return makeRes(200, {
            jobs: [
              {
                id: 2,
                name: "web-build",
                status: "in_progress",
                conclusion: null,
                run_attempt: 1,
                steps: [
                  { name: "build (route tree is up to date)", status: "completed", conclusion: "success" },
                  { name: "upload admin-web-dist", status: "completed", conclusion: "success" },
                  { name: "save React Compiler build cache", status: "in_progress", conclusion: null },
                ],
              },
            ],
          });
        }
        if (url.includes("/artifacts?")) {
          return makeRes(200, {
            artifacts: [
              {
                id: 501,
                name: "admin-web-dist",
                expired: false,
                created_at: "2026-12-31T10:00:00Z",
                archive_download_url: "https://api.github.com/zip/501",
              },
            ],
          });
        }
        return makeRes(200, Buffer.from("zip-bytes"));
      },
      sleepImpl: async () => {},
      extractImpl: (_zip, dest) => {
        mkdirSync(dest, { recursive: true });
        writeFileSync(join(dest, "index.html"), "ok");
      },
      logImpl: () => {},
    });
    assert.equal(earlyRes.artifactId, 501);
    assert.equal(earlyRes.readyViaStep, true);

    await assert.rejects(
      () =>
        waitForWorkflowArtifact({
          repo: "o/r",
          runId: "99",
          runAttempt: 1,
          jobName: "web-build",
          readyStep: "upload admin-web-dist",
          artifactName: "admin-web-dist",
          destDir: join(work, "dist-early-fail"),
          token: "tok",
          pollMs: 10,
          timeoutMs: 5_000,
          fetchImpl: async () =>
            makeRes(200, {
              jobs: [
                {
                  id: 2,
                  name: "web-build",
                  status: "in_progress",
                  conclusion: null,
                  steps: [{ name: "build (route tree is up to date)", status: "completed", conclusion: "failure" }],
                },
              ],
            }),
          sleepImpl: async () => {},
          logImpl: () => {},
        }),
      /step "build \(route tree is up to date\)" completed with conclusion "failure"/,
    );

    // 7) Early handoff keeps observing upstream failures/cancellations/timeouts during artifact propagation delay.
    for (const terminalConclusion of ["failure", "cancelled", "timed_out"]) {
      let jobCalls = 0;
      await assert.rejects(
        () =>
          waitForWorkflowArtifact({
            repo: "o/r",
            runId: "99",
            runAttempt: 1,
            jobName: "web-build",
            readyStep: "upload admin-web-dist",
            artifactName: "admin-web-dist",
            destDir: join(work, `dist-prop-${terminalConclusion}`),
            token: "tok",
            pollMs: 10,
            timeoutMs: 5_000,
            fetchImpl: async (url) => {
              if (url.includes("/attempts/1/jobs")) {
                jobCalls++;
                if (jobCalls === 1) {
                  return makeRes(200, {
                    jobs: [
                      {
                        id: 2,
                        name: "web-build",
                        status: "in_progress",
                        conclusion: null,
                        steps: [{ name: "upload admin-web-dist", status: "completed", conclusion: "success" }],
                      },
                    ],
                  });
                }
                return makeRes(200, {
                  jobs: [
                    {
                      id: 2,
                      name: "web-build",
                      status: "completed",
                      conclusion: terminalConclusion,
                      steps: [{ name: "upload admin-web-dist", status: "completed", conclusion: "success" }],
                    },
                  ],
                });
              }
              return makeRes(200, { artifacts: [] });
            },
            sleepImpl: async () => {},
            logImpl: () => {},
          }),
        new RegExp(`conclusion "${terminalConclusion}"`),
      );
      assert.equal(jobCalls, 2, `must re-check upstream job on missing artifact (${terminalConclusion})`);
    }

    // 8) Adaptive polling keeps 8 concurrent shards over a full 5-minute wait well within GitHub API quota,
    //    and HTTP 403 rate-limit responses honor Retry-After / X-RateLimit-Reset without failing terminally.
    let simNow = 10_000_000;
    let totalJobCalls = 0;
    await assert.rejects(
      () =>
        waitForWorkflowArtifact({
          repo: "o/r",
          runId: "99",
          runAttempt: 1,
          jobName: "web-build",
          readyStep: "upload admin-web-dist",
          artifactName: "admin-web-dist",
          destDir: join(work, "dist-quota"),
          token: "tok",
          pollMs: 1_500,
          maxPollMs: 10_000,
          timeoutMs: 300_000,
          nowImpl: () => simNow,
          sleepImpl: async (ms) => {
            simNow += ms;
          },
          fetchImpl: async () => {
            totalJobCalls++;
            return makeRes(200, { jobs: [{ id: 2, name: "web-build", status: "queued", conclusion: null }] });
          },
          logImpl: () => {},
        }),
      /timed out/,
    );
    assert.ok(
      totalJobCalls * 8 < 500,
      `expected adaptive polling across 8 shards over 5m to stay < 500 reqs, got ${totalJobCalls} * 8 = ${totalJobCalls * 8}`,
    );

    let rlNow = 20_000_000;
    const rlSleeps = [];
    let rlCalls = 0;
    const rlRes = await waitForWorkflowArtifact({
      repo: "o/r",
      runId: "99",
      runAttempt: 1,
      jobName: "web-build",
      artifactName: "admin-web-dist",
      destDir: join(work, "dist-ratelimit"),
      requireFile: "index.html",
      token: "tok",
      pollMs: 1_500,
      timeoutMs: 60_000,
      nowImpl: () => rlNow,
      sleepImpl: async (ms) => {
        rlSleeps.push(ms);
        rlNow += ms;
      },
      fetchImpl: async (url) => {
        if (url.includes("/attempts/1/jobs")) {
          rlCalls++;
          if (rlCalls === 1) {
            return makeRes(403, "API rate limit exceeded", {
              "x-ratelimit-remaining": "0",
              "retry-after": "4",
            });
          }
          return makeRes(200, { jobs: [{ id: 2, name: "web-build", status: "completed", conclusion: "success" }] });
        }
        if (url.includes("/artifacts?")) {
          return makeRes(200, {
            artifacts: [
              {
                id: 502,
                name: "admin-web-dist",
                expired: false,
                created_at: "2026-12-31T10:00:00Z",
                archive_download_url: "https://api.github.com/zip/502",
              },
            ],
          });
        }
        return makeRes(200, Buffer.from("zip-bytes"));
      },
      extractImpl: (_zip, dest) => {
        mkdirSync(dest, { recursive: true });
        writeFileSync(join(dest, "index.html"), "ok");
      },
      logImpl: () => {},
    });
    assert.equal(rlRes.artifactId, 502);
    assert.ok(rlSleeps[0] >= 4_000, `expected Retry-After >= 4000ms to be honored, got ${rlSleeps[0]}`);

    // 9) Download path honors HTTP 403 rate-limit (X-RateLimit-Reset) and HTTP 429 (Retry-After: 20) within timeout.
    let dlNow = 30_000_000;
    const dlSleeps = [];
    let dlCalls = 0;
    const dlRes = await waitForWorkflowArtifact({
      repo: "o/r",
      runId: "99",
      runAttempt: 1,
      jobName: "web-build",
      artifactName: "admin-web-dist",
      destDir: join(work, "dist-dl-ratelimit"),
      requireFile: "index.html",
      token: "tok",
      pollMs: 1_500,
      timeoutMs: 120_000,
      nowImpl: () => dlNow,
      sleepImpl: async (ms) => {
        dlSleeps.push(ms);
        dlNow += ms;
      },
      fetchImpl: async (url) => {
        if (url.includes("/attempts/1/jobs")) {
          return makeRes(200, { jobs: [{ id: 2, name: "web-build", status: "completed", conclusion: "success" }] });
        }
        if (url.includes("/artifacts?")) {
          return makeRes(200, {
            artifacts: [
              {
                id: 503,
                name: "admin-web-dist",
                expired: false,
                created_at: "2026-12-31T10:00:00Z",
                archive_download_url: "https://api.github.com/zip/503",
              },
            ],
          });
        }
        if (url === "https://api.github.com/zip/503") {
          dlCalls++;
          if (dlCalls === 1) {
            return makeRes(403, "API rate limit exceeded", {
              "x-ratelimit-remaining": "0",
              "x-ratelimit-reset": String(Math.ceil((dlNow + 7_000) / 1000)),
            });
          }
          if (dlCalls === 2) {
            return makeRes(429, "Too Many Requests", {
              "retry-after": "20",
            });
          }
          return makeRes(200, Buffer.from("zip-bytes"));
        }
        throw new Error(`unexpected url: ${url}`);
      },
      extractImpl: (_zip, dest) => {
        mkdirSync(dest, { recursive: true });
        writeFileSync(join(dest, "index.html"), "ok");
      },
      logImpl: () => {},
    });
    assert.equal(dlRes.artifactId, 503);
    assert.equal(dlCalls, 3);
    assert.equal(dlSleeps.length, 2);
    assert.ok(dlSleeps[0] >= 7_000, `expected download 403 X-RateLimit-Reset >= 7000ms, got ${dlSleeps[0]}`);
    assert.ok(dlSleeps[1] >= 20_000, `expected download 429 Retry-After >= 20000ms, got ${dlSleeps[1]}`);

    // 9b) Download Retry-After exceeding remaining timeout aborts immediately without violating requested backoff.
    let shortDlNow = 40_000_000;
    let shortDlCalls = 0;
    const shortDlSleeps = [];
    await assert.rejects(
      () =>
        waitForWorkflowArtifact({
          repo: "o/r",
          runId: "99",
          runAttempt: 1,
          jobName: "web-build",
          artifactName: "admin-web-dist",
          destDir: join(work, "dist-dl-short-budget"),
          token: "tok",
          pollMs: 1_500,
          timeoutMs: 5_000,
          nowImpl: () => shortDlNow,
          sleepImpl: async (ms) => {
            shortDlSleeps.push(ms);
            shortDlNow += ms;
          },
          fetchImpl: async (url) => {
            if (url.includes("/attempts/1/jobs")) {
              return makeRes(200, { jobs: [{ id: 2, name: "web-build", status: "completed", conclusion: "success" }] });
            }
            if (url.includes("/artifacts?")) {
              return makeRes(200, {
                artifacts: [
                  {
                    id: 504,
                    name: "admin-web-dist",
                    expired: false,
                    created_at: "2026-12-31T10:00:00Z",
                    archive_download_url: "https://api.github.com/zip/504",
                  },
                ],
              });
            }
            if (url === "https://api.github.com/zip/504") {
              shortDlCalls++;
              return makeRes(429, "Too Many Requests", { "retry-after": "20" });
            }
            throw new Error(`unexpected url: ${url}`);
          },
          logImpl: () => {},
        }),
      /HTTP 429/,
    );
    assert.equal(shortDlCalls, 1, "must abort immediately without retrying when Retry-After exceeds remaining budget");
    assert.equal(shortDlSleeps.length, 0, "must not sleep past remaining timeout only to retry early");
  } finally {
    rmSync(work, { recursive: true, force: true });
  }
});
});
