import { readFileSync } from "node:fs";
import { resolve } from "node:path";

import { describe, expect, it } from "vite-plus/test";

const ICONS_SOURCE = readFileSync(resolve(import.meta.dirname, "icons.ts"), "utf8");

describe("icons facade", () => {
  it("uses direct @tabler/icons-react/icons/* subpath exports instead of the root barrel", () => {
    const runtimeBarrelImports = ICONS_SOURCE.split("\n").filter(
      (line) =>
        /from\s+["']@tabler\/icons-react["']/.test(line) && !/^\s*import\s+type\b/.test(line),
    );
    expect(runtimeBarrelImports).toEqual([]);

    const subpathExports = [
      ...ICONS_SOURCE.matchAll(
        /export\s+\{\s*default\s+as\s+\w+\s*\}\s+from\s+["']@tabler\/icons-react\/icons\/Icon\w+["'];/g,
      ),
    ];
    expect(subpathExports.length).toBeGreaterThanOrEqual(100);
  });
});
