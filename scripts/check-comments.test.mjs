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
