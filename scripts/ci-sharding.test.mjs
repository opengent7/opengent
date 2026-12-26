import assert from "node:assert/strict";
import { chmodSync, mkdirSync, mkdtempSync, readdirSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join, resolve } from "node:path";
import { spawnSync } from "node:child_process";
import test from "node:test";
import { fileURLToPath } from "node:url";

import {
  FALLBACK_EXIT_CODE,
  FallbackError,
  extractGoTestFunctions,
  listTestsFromFiles,
  listTestsFromPackageMeta,
} from "./ci/list-go-tests.mjs";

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

test("list-go-tests.mjs matches Go test/fuzz/example discovery rules including TestMain(*testing.T), local type aliases, and Example comment groups", () => {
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

// Non-test functions that Go ignores (not compile errors)
func Testlowercase(t *testing.T) {}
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

// Benchmarks are ignored
func BenchmarkHotPath(b *testing.B) {}

// Examples (go/doc/example.go last comment group rules)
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
func ExampleBlankLineBeforeOutput() {
	fmt.Println("ok")
	// description

	// Output: ok
}
func ExampleCodeAfterOutput() {
	// Output: ok
	fmt.Println("ok")
}
func ExampleAdjacentDescriptionNotExecutable() {
	fmt.Println("ok")
	// description
	// Output: ok
}
func ExampleInlineCommentThenOutput() {
	fmt.Println("ok") // note
	// Output: ok
}
func ExampleTrailingCommentNotExecutable() {
	fmt.Println("ok")
	// Output: ok

	// trailing note
}
func ExampleNoOutput() {
	_ = "// Output: fake inside string"
}
func Examplelowercase() {
	// Output: nope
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
func Example_tab_spacing() {
	fmt.Println("ok")
	// Unordered	output: ok
}
func Example_nospace_cap() {
	fmt.Println("ok")
	//Output: ok
}
func Example_nospace_lower_directive() {
	fmt.Println("ok")
	//output:ok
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
    "ExampleBlankLineBeforeOutput",
    "ExampleCodeAfterOutput",
    "ExampleInlineCommentThenOutput",
    "Example_empty",
    "Example_directive",
    "Example_nospace_cap",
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

test("list-go-tests.mjs never silently skips malformed, generic, or unproved Test*/Fuzz* signatures and fails closed on syntax errors", () => {
  const fallbackCases = [
    ["generic test", 'package p\nimport "testing"\nfunc TestGen[T any](t *testing.T) {}\n'],
    ["generic fuzz", 'package p\nimport "testing"\nfunc FuzzGen[T any](f *testing.F) {}\n'],
    ["extra param", 'package p\nimport "testing"\nfunc TestHelper(t *testing.T, extra int) {}\n'],
    ["return value", 'package p\nimport "testing"\nfunc TestReturns(t *testing.T) bool { return true }\n'],
    ["wrong fuzz param", 'package p\nimport "testing"\nfunc FuzzWrong(t *testing.T) {}\n'],
    ["wrong TestMain param", 'package p\nimport "testing"\nfunc TestMain(x int) {}\n'],
    ["fake testing import", 'package p\nimport "example.com/fake/testing"\nfunc TestFakePkg(t *testing.T) {}\n'],
    ["blank testing import", 'package p\nimport _ "testing"\nfunc TestBlank(t *testing.T) {}\n'],
    ["unproved external alias", 'package p\nimport "example.com/other"\nfunc TestOther(t *other.T) {}\n'],
    ["generic example", "package p\nfunc ExampleGen[T any]() {\n\t// Output: ok\n}\n"],
    ["example with param", "package p\nfunc ExampleParam(x int) {\n\t// Output: ok\n}\n"],
    ["example with return", "package p\nfunc ExampleRet() int {\n\t// Output: ok\n\treturn 1\n}\n"],
  ];

  for (const [label, src] of fallbackCases) {
    assert.throws(
      () => extractGoTestFunctions(src, `${label}.go`),
      (err) => err instanceof FallbackError && err.exitCode === FALLBACK_EXIT_CODE,
      `expected FallbackError (exit ${FALLBACK_EXIT_CODE}) for ${label}`,
    );
  }

  // CLI exits with exact FALLBACK_EXIT_CODE (65) on generic/malformed test functions
  const work = mkdtempSync(join(tmpdir(), "og-ci-fallback-cli-"));
  try {
    const genFile = join(work, "gen_test.go");
    writeFileSync(genFile, 'package p\nimport "testing"\nfunc TestGen[T any](t *testing.T) {}\n');
    const res = spawnSync(process.execPath, [listGoTestsScript, genFile], { encoding: "utf8" });
    assert.equal(res.status, FALLBACK_EXIT_CODE, `expected exit ${FALLBACK_EXIT_CODE}, got ${res.status}: ${res.stderr}`);
  } finally {
    rmSync(work, { recursive: true, force: true });
  }

  // Syntax errors throw regular Error (exit 1, fail closed)
  assert.throws(() => extractGoTestFunctions("package x\nvar s = `unterminated", "bad1.go"), /unterminated raw string/);
  assert.throws(() => extractGoTestFunctions("package x\n/* unterminated", "bad2.go"), /unterminated block comment/);
  assert.throws(() => extractGoTestFunctions("package x\nfunc TestX(t *testing.T) {", "bad3.go"), /unbalanced '\{' \/ '\}'/);
  assert.throws(() => extractGoTestFunctions('package x\nvar s = "bad\\\n"', "bad4.go"), /invalid escape/);
});

test("list-go-tests.mjs matches real go test -vet=off -list '.*' on TestMain(*testing.T), local aliases, Example comment groups, and rejects TestFoo[T any]", (t) => {
  const goCheck = spawnSync("go", ["version"], { encoding: "utf8" });
  if (goCheck.status !== 0) {
    t.skip("go binary not available in PATH");
    return;
  }

  const work = mkdtempSync(join(tmpdir(), "og-ci-diff-parity-"));
  try {
    writeFileSync(join(work, "go.mod"), "module example.com/diffparity\n\ngo 1.21\n");

    const okDir = join(work, "okpkg");
    mkdirSync(okDir, { recursive: true });
    const okFile = join(okDir, "parity_test.go");
    writeFileSync(
      okFile,
      `package okpkg

import (
	"fmt"
	"testing"
)

type T = testing.T
type F = testing.F

func TestMain(t *testing.T) {}
func TestEmptyResult(t *testing.T) () {}
func TestAlias(t *T) {}
func FuzzAlias(f *F) {}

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

func Example_tab_spacing() {
	fmt.Println("ok")
	// Unordered	output: ok
}

func Example_nospace_cap() {
	fmt.Println("ok")
	//Output: ok
}

func Example_nospace_lower_directive() {
	fmt.Println("ok")
	//output:ok
}

func ExampleAdjacentComment() {
	fmt.Println("ok")
	// description
	// Output: ok
}

func ExampleBlankLineComment() {
	fmt.Println("ok")
	// description

	// Output: ok
}

func ExampleTrailingComment() {
	fmt.Println("ok")
	// Output: ok

	// trailing note
}

func ExampleInlineAdjacent() {
	fmt.Println("ok") // note
	// Output: ok
}

func ExampleCodeAfterOutput() {
	// Output: ok
	fmt.Println("ok")
}
`,
    );

    const goRes = spawnSync("go", ["test", "-vet=off", "-list", ".*", "./okpkg"], {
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

    // Generic test function: both list-go-tests.mjs (FallbackError) and real go test -list fail closed.
    const badDir = join(work, "badpkg");
    mkdirSync(badDir, { recursive: true });
    const badFile = join(badDir, "bad_test.go");
    writeFileSync(badFile, 'package badpkg\nimport "testing"\nfunc TestFoo[T any](t *testing.T) {}\n');

    assert.throws(() => listTestsFromFiles([badFile]), (err) => err instanceof FallbackError);
    const badGoRes = spawnSync("go", ["test", "-vet=off", "-list", ".*", "./badpkg"], {
      cwd: work,
      encoding: "utf8",
    });
    assert.notEqual(badGoRes.status, 0, "real go test -list must reject generic TestFoo[T any]");
  } finally {
    rmSync(work, { recursive: true, force: true });
  }
});

test("list-go-tests.mjs parses all real repository test files in sharded packages without error and excludes TestMain(*testing.M)", () => {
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
    assert.ok(!funcs.includes("TestMain"), `TestMain(*testing.M) must not be listed in ${dir}`);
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

test("go-test-shard.sh falls back to native go test -list on unrecognized/empty signatures, fails closed on compiler errors, and never drops an empty heavy package", () => {
  const work = mkdtempSync(join(tmpdir(), "og-ci-shard-fallback-"));
  try {
    const testDir = join(work, "pkg-test");
    const svcDir = join(work, "pkg-svc");
    mkdirSync(testDir, { recursive: true });
    mkdirSync(svcDir, { recursive: true });

    // Generic test triggers exit 65 -> fallback to native `go test -tags=integration -list '.*' ./test`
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
    const rFail = spawnSync("bash", [testShardScript, "2", "0"], {
      cwd: repoRoot,
      env: { ...process.env, GO_BIN: failNativeGo, GO_SHARD_DRY_RUN: "1" },
      encoding: "utf8",
    });
    assert.equal(rFail.status, 2, `must fail closed with native go test -list exit code 2, got ${rFail.status}`);

    // 2) When native `go test -list` succeeds (e.g. external package type alias), tests are discovered via fallback.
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
  printf '%s\\n' TestFromFallback
  exit 0
fi
exit 99
`,
    );
    const seenTst = [];
    for (let i = 0; i < 2; i++) {
      const rOk = spawnSync("bash", [testShardScript, "2", String(i)], {
        cwd: repoRoot,
        env: { ...process.env, GO_BIN: okNativeGo, GO_SHARD_DRY_RUN: "1" },
        encoding: "utf8",
      });
      assert.equal(rOk.status, 0, `fallback shard ${i} failed: ${rOk.stderr}`);
      for (const line of rOk.stdout.split(/\r?\n/)) {
        if (line.startsWith("TST ")) seenTst.push(line.slice(4));
      }
    }
    assert.deepEqual(seenTst, ["TestFromFallback"]);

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
      const rKeep = spawnSync("bash", [testShardScript, "2", String(i)], {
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

test("go-race-shard.sh uses zero-compile go list -race, shards factoryctl + packages with zero duplicates, falls back cleanly, and propagates exact failure codes", () => {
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
    const rFcFallbackFail = spawnSync("bash", [raceShardScript, "4", "0"], {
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
    const rListFail = spawnSync("bash", [raceShardScript, "4", "0"], {
      cwd: repoRoot,
      env: { ...process.env, GO_BIN: failRaceList, GO_SHARD_DRY_RUN: "1" },
      encoding: "utf8",
    });
    assert.equal(rListFail.status, 5, "go list -race failure must propagate exit code 5");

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
