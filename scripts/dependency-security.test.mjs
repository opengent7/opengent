import assert from "node:assert/strict";
import { createRequire } from "node:module";
import test from "node:test";

// Resolve through the real CLI dependency chain so an unapplied pnpm patch fails CI.
const admin = createRequire(new URL("../admin-web/package.json", import.meta.url));
const shadcn = createRequire(admin.resolve("shadcn"));
const glob = createRequire(shadcn.resolve("fast-glob"));
const micromatch = createRequire(glob.resolve("micromatch"));
const braces = micromatch("braces");

test("braces rejects pathological nesting before recursive AST processing", () => {
  for (const [open, close] of [
    ["{", "}"],
    ["(", ")"],
  ]) {
    const pattern = open.repeat(4000) + "a,b" + close.repeat(4000);
    for (const operation of [braces.parse, braces.compile, braces.expand]) {
      assert.throws(() => operation(pattern), {
        name: "SyntaxError",
        message: /nesting exceeds max depth/,
      });
    }
  }
});

test("direct AST inputs also enforce the nesting bound", () => {
  for (const operation of [braces.compile, braces.expand, braces.stringify]) {
    let ast = { type: "text", value: "safe" };
    for (let depth = 0; depth < 4000; depth++) {
      ast = { type: "paren", nodes: [ast] };
    }
    assert.throws(() => operation(ast), {
      name: "SyntaxError",
      message: /nesting exceeds max depth/,
    });
  }
});

test("ordinary glob expansion and matching remain compatible", () => {
  assert.deepEqual(braces.expand("src/{components,features}/file{1..3}.ts"), [
    "src/components/file1.ts",
    "src/components/file2.ts",
    "src/components/file3.ts",
    "src/features/file1.ts",
    "src/features/file2.ts",
    "src/features/file3.ts",
  ]);
  assert.deepEqual(glob("micromatch")(["src/a.ts", "src/b.tsx", "src/c.js"], "src/*.{ts,tsx}"), [
    "src/a.ts",
    "src/b.tsx",
  ]);
});
