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

    const createLog = join(work, "created-dbs.log");
    const dropLog = join(work, "dropped-dbs.log");
    const envLog = join(work, "phase-envs.log");
    const fakeCreateDB = makeFakeGo(
      work,
      "fake-create-db",
      `echo "$2" >> ${JSON.stringify(createLog)}`,
    );
    const fakeDropDB = makeFakeGo(
      work,
      "fake-drop-db",
      `shift; for d in "$@"; do echo "$d" >> ${JSON.stringify(dropLog)}; done`,
    );

    // failRules is a list of [substringMatch, exitCode] pairs evaluated on `go test` arguments
    const makeShardGo = (name, failRules = []) => {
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
        work,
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
  printf 'DB=%s ARGS=%s\\n' "\${OPENGENT_TEST_DATABASE_URL:-UNSET}" "$*" >> ${JSON.stringify(envLog)}
${ruleChecks}
  echo "--- PASS: TestOk (0.01s)"
  exit 0
fi
exit 99
`,
      );
    };

    // 1) Dry-run determinism & 100% lifecycle/store partitioning without drops or duplicates
    const okGo = makeShardGo("fake-go-ok");
    const runDryPartition = async () => {
      const seen = { pkg: [], svc: [], lc: [], st: [], tst: [], sdk: 0 };
      for (let i = 0; i < 3; i++) {
        const res = await spawnAsync("bash", [testShardScript, "3", String(i)], {
          cwd: repoRoot,
          env: { ...process.env, GO_BIN: okGo, GO_SHARD_DRY_RUN: "1" },
          encoding: "utf8",
        });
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
    const firstPass = await runDryPartition();
    const secondPass = await runDryPartition();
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
    const baseURL = "postgres://opengent:opengent@127.0.0.1:5432/opengent?sslmode=disable";
    const runWithSharedDB = async (goBin) => {
      writeFileSync(createLog, "");
      writeFileSync(dropLog, "");
      writeFileSync(envLog, "");
      const res = await spawnAsync("bash", [testShardScript, "1", "0"], {
        cwd: repoRoot,
        env: {
          ...process.env,
          GO_BIN: goBin,
          OPENGENT_TEST_DATABASE_URL: baseURL,
          PG_CREATE_DB_CMD: fakeCreateDB,
          PG_DROP_DB_CMD: fakeDropDB,
        },
        encoding: "utf8",
      });
      const createdTokens = readFileSync(createLog, "utf8").trim().split(/\r?\n/).filter(Boolean);
      const droppedTokens = readFileSync(dropLog, "utf8").trim().split(/\r?\n/).filter(Boolean);
      const envLines = readFileSync(envLog, "utf8").trim().split(/\r?\n/).filter(Boolean);
      return { res, createdTokens, droppedTokens, envLines };
    };

    const runA = await runWithSharedDB(okGo);
    assert.equal(runA.res.status, 0, `parallel shard execution A failed: ${runA.res.stderr}`);
    const runB = await runWithSharedDB(okGo);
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
      `${prefixA}_test`,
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
      runA.envLines.some((l) => l.includes(`DB=postgres://opengent:opengent@127.0.0.1:5432/${prefixA}_test?sslmode=disable`) && l.includes("./test")),
      `server/test phase must receive ${prefixA}_test URL: ${runA.envLines.join("\n")}`,
    );

    // 3) B1 failure-injection matrix: failures in first, middle, final, and multiple dedicated packages must NEVER be swallowed
    //    Note: LPT sorts replay (22) -> eval (15) -> handler (8) by weight descending.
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
    for (const tc of dedicatedFailureCases) {
      const failGo = makeShardGo(`fake-go-ded-${tc.label.replace(/[^a-zA-Z0-9_-]/g, "_")}`, tc.rules);
      const runFail = await runWithSharedDB(failGo);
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
    const failLcGo = makeShardGo("fake-go-lc-13", [["./internal/lifecycle", 13]]);
    const runFailLc = await runWithSharedDB(failLcGo);
    assert.equal(runFailLc.res.status, 13, `must propagate failing lifecycle phase exit code 13, got ${runFailLc.res.status}: ${runFailLc.res.stderr}`);
    assert.ok(runFailLc.res.stdout.includes("TestForcedFailure_13"), "failing phase output must be preserved");

    const failStGo = makeShardGo("fake-go-st-15", [["./internal/store", 15]]);
    const runFailSt = await runWithSharedDB(failStGo);
    assert.equal(runFailSt.res.status, 15, `must propagate failing store phase exit code 15, got ${runFailSt.res.status}: ${runFailSt.res.stderr}`);
    assert.ok(runFailSt.res.stdout.includes("TestForcedFailure_15"), "failing store phase output must be preserved");

    // 5) R2-B1: CREATE DATABASE failure scoping — only DBs whose CREATE succeeded may be dropped on EXIT
    const makeFailingCreateDB = (name, failOnCallIndex) => {
      const counterFile = join(work, `${name}.count`);
      writeFileSync(counterFile, "0");
      return makeFakeGo(
        work,
        name,
        `
n=$(cat ${JSON.stringify(counterFile)})
n=$((n + 1))
echo "$n" > ${JSON.stringify(counterFile)}
if [ "$n" -eq ${failOnCallIndex} ]; then
  echo "ERROR: database $2 already exists" >&2
  exit 23
fi
echo "$2" >> ${JSON.stringify(createLog)}
`,
      );
    };

    // 5a) First DB creation fails -> 0 DBs dropped
    writeFileSync(createLog, "");
    writeFileSync(dropLog, "");
    const failFirstCreate = makeFailingCreateDB("fake-create-fail-1", 1);
    const rFailFirst = await spawnAsync("bash", [testShardScript, "1", "0"], {
      cwd: repoRoot,
      env: {
        ...process.env,
        GO_BIN: okGo,
        OPENGENT_TEST_DATABASE_URL: baseURL,
        PG_CREATE_DB_CMD: failFirstCreate,
        PG_DROP_DB_CMD: fakeDropDB,
      },
      encoding: "utf8",
    });
    assert.equal(rFailFirst.status, 23, `expected exit 23 when first DB create fails, got ${rFailFirst.status}`);
    assert.deepEqual(
      readFileSync(dropLog, "utf8").trim().split(/\r?\n/).filter(Boolean),
      [],
      "when first CREATE DATABASE fails, 0 DBs must be dropped",
    );

    // 5b) Second DB creation collides -> ONLY first DB dropped (never the colliding 2nd or unattempted 3rd+)
    writeFileSync(createLog, "");
    writeFileSync(dropLog, "");
    const failSecondCreate = makeFailingCreateDB("fake-create-fail-2", 2);
    const rFailSecond = await spawnAsync("bash", [testShardScript, "1", "0"], {
      cwd: repoRoot,
      env: {
        ...process.env,
        GO_BIN: okGo,
        OPENGENT_TEST_DATABASE_URL: baseURL,
        PG_CREATE_DB_CMD: failSecondCreate,
        PG_DROP_DB_CMD: fakeDropDB,
      },
      encoding: "utf8",
    });
    assert.equal(rFailSecond.status, 23, `expected exit 23 when second DB create fails, got ${rFailSecond.status}`);
    const createdBeforeCollision = readFileSync(createLog, "utf8").trim().split(/\r?\n/).filter(Boolean);
    const droppedAfterCollision = readFileSync(dropLog, "utf8").trim().split(/\r?\n/).filter(Boolean);
    assert.equal(createdBeforeCollision.length, 1, `expected exactly 1 DB created before 2nd failed, got ${JSON.stringify(createdBeforeCollision)}`);
    assert.deepEqual(
      droppedAfterCollision,
      createdBeforeCollision,
      "EXIT trap must drop ONLY the first successfully created DB and never the colliding 2nd or unattempted DBs",
    );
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
});
