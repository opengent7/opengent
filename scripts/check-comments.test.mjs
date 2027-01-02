import assert from "node:assert/strict";
import test from "node:test";

import { checkPythonSource, checkTypeScriptSource } from "./check-comments.mjs";

test("TypeScript checker allows license headers, directives, and external comments", () => {
  const src = `// SPDX-License-Identifier: AGPL-3.0-only
// Copyright 2026 OpenGent Authors

/// <reference types="vite/client" />

// external: Safari drops cookie writes inside cross-origin redirects.
// Keep this storage fallback until WebKit fixes bug 12345.
export function foo() {
  // oxlint-disable-next-line react/no-array-index-key -- external library slot order
  // @ts-expect-error upstream types omit optional flag
  return "https://example.com//not-a-comment";
}
`;
  assert.deepEqual(checkTypeScriptSource("admin-web/src/foo.ts", src), []);
});

test("TypeScript checker rejects JSDoc, inline explanations, bare disable, and TODO in external", () => {
  const src = `/** Regular doc comment */
export function foo(x: number) {
  // increment x
  // oxlint-disable-next-line
  // external: TODO remove workaround
  return x + 1;
}
`;
  const violations = checkTypeScriptSource("admin-web/src/foo.ts", src);
  assert.equal(violations.length, 4);
});

test("TypeScript checker handles JSX comments and regex literals accurately", () => {
  const src = `export function View() {
  const re = /https:\\/\\/example\\.com/;
  return (
    <div>
      {/* disallowed jsx comment */}
      {re.source}
    </div>
  );
}
`;
  const violations = checkTypeScriptSource("admin-web/src/View.tsx", src);
  assert.equal(violations.length, 1);
  assert.equal(violations[0].line, 5);
});

test("Python checker allows directives, license headers, and external comments", () => {
  const src = `#!/usr/bin/env python3
# SPDX-License-Identifier: MIT

# external: PyYAML parses YAML 1.1 booleans; OpenAPI 3.1 requires YAML 1.2.
from .models import *  # noqa: F403
x = 1  # type: ignore[assignment]
`;
  assert.deepEqual(checkPythonSource("sdk/python/opengent/foo.py", src), []);
});

test("Python checker rejects regular comments and TODO inside external", () => {
  const src = `# normal explanation
# external: TODO remove later
x = "https://example.com/#not-a-comment"
`;
  const violations = checkPythonSource("sdk/python/opengent/foo.py", src);
  assert.equal(violations.length, 2);
});

test("TypeScript checker boundary matrix: shebang terminators, literals, templates, JSX, regex, division, EOF, and CRLF", () => {
  const matrix = [
    {
      name: "commentless fast-path",
      file: "admin-web/src/plain.ts",
      src: "export const x = 1 + 2;\n",
      want: [],
    },
    {
      name: "shebang with LF",
      file: "admin-web/src/sb-lf.ts",
      src: "#!/usr/bin/env node\n// forbidden-lf\nconst n = 1;\n",
      want: ["// forbidden-lf"],
    },
    {
      name: "shebang with CRLF",
      file: "admin-web/src/sb-crlf.ts",
      src: "#!/usr/bin/env node\r\n// forbidden-crlf\r\nconst n = 1;\r\n",
      want: ["// forbidden-crlf"],
    },
    {
      name: "shebang with CR",
      file: "admin-web/src/sb-cr.ts",
      src: "#!/usr/bin/env node\r// forbidden-cr\nconst n = 1;\n",
      want: ["// forbidden-cr"],
    },
    {
      name: "shebang with U+2028",
      file: "admin-web/src/sb-ls.ts",
      src: "#!/usr/bin/env node\u2028// forbidden-ls\nconst n = 1;\n",
      want: ["// forbidden-ls"],
    },
    {
      name: "shebang with U+2029",
      file: "admin-web/src/sb-ps.ts",
      src: "#!/usr/bin/env node\u2029// forbidden-ps\nconst n = 1;\n",
      want: ["// forbidden-ps"],
    },
    {
      name: "shebang only file",
      file: "admin-web/src/sb-only.ts",
      src: "#!/usr/bin/env node",
      want: [],
    },
    {
      name: "nested tagged templates, JSX text/attrs, regex char class, division, empty blocks, EOF",
      file: "admin-web/src/complex.tsx",
      src: `#!/usr/bin/env node
export const s = tag\`https://example.com /* not */ \${tag\`// inner \${/* nested-template */ 1}\`} // not\`;
export const r = /[/*]//g;
export const d = 10 / 2 /* between-div */ / 5;
export function empty(/* param */) { /* body */ }
export const arr = [/* elem */];
export const C = () => <div title="http://a/*b*/">http://c /* text */ {/* jsx-comment */}</div>;
// trailing-eof`,
      want: [
        "/* nested-template */",
        "/* between-div */",
        "/* param */",
        "/* body */",
        "/* elem */",
        "/* jsx-comment */",
        "// trailing-eof",
      ],
    },
    {
      name: "unterminated block comment reports violation",
      file: "admin-web/src/unterminated.ts",
      src: "export const a = 1; /* unterminated",
      want: ["/* unterminated"],
    },
  ];

  for (const tc of matrix) {
    const violations = checkTypeScriptSource(tc.file, tc.src);
    assert.deepEqual(
      violations.map((v) => v.text),
      tc.want,
      `matrix case failed: ${tc.name}`,
    );
  }
});

test("TypeScript checker scales linearly on literal-heavy slash-free sources", () => {
  const src = `// leading-bad\nexport const items = [${Array.from({ length: 40_000 }, (_, i) => `"item_${i}"`).join(",")}];\n`;
  const start = performance.now();
  const violations = checkTypeScriptSource("admin-web/src/many-literals.ts", src);
  const elapsedMs = performance.now() - start;
  assert.deepEqual(
    violations.map((v) => v.text),
    ["// leading-bad"],
  );
  assert.ok(elapsedMs < 2000, `expected linear-time scan (<2000ms), took ${elapsedMs.toFixed(1)}ms`);
});

test("Python checker preserves tokenization error contract on commentless malformed sources", () => {
  assert.deepEqual(checkPythonSource("sdk/python/opengent/plain.py", "x = 1 + 2\n"), []);
  assert.throws(
    () => checkPythonSource("sdk/python/opengent/unclosed_paren.py", "x = (\n"),
    /TokenError/,
  );
  assert.throws(
    () => checkPythonSource("sdk/python/opengent/unclosed_str.py", 'x = """abc'),
    /TokenError/,
  );
});
