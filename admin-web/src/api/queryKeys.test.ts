import { describe, expect, it } from "vite-plus/test";

import { readRawSources } from "~/test/rawSources";

const ROOTS = new Set(["platform", "me", "public", "catalog"]);
const TENANT_ROOT_OWNER = "../features/tenants/api.ts";

const sources = readRawSources(import.meta.url, {
  dir: "..",
  extensions: [".ts", ".tsx"],
  exclude: (rel) => /\.test\.tsx?$/.test(rel) || rel === "../routeTree.gen.ts",
});

function firstElements(source: string): string[] {
  const out: string[] = [];
  for (const [, first] of source.matchAll(/queryKey:\s*\[\s*([^\],\s]+)/g)) out.push(first!);
  for (const [, block] of source.matchAll(/export const \w+Keys = \{([\s\S]*?)\n\};/g)) {
    for (const [, first] of block!.matchAll(/(?:=>|:)\s*\[\s*([^\],\s]+)/g)) out.push(first!);
  }
  return out;
}

describe("query keys", () => {
  it("start with a key factory spread or a known root, and derive tenant keys from tenantKeys", () => {
    const bad: string[] = [];
    let checked = 0;
    for (const [file, source] of Object.entries(sources)) {
      for (const first of firstElements(source)) {
        checked++;
        const literal = /^"([^"]+)"$/.exec(first);
        if (first.startsWith("...")) continue;
        if (literal && ROOTS.has(literal[1]!)) continue;
        if (literal && literal[1] === "tenant" && file === TENANT_ROOT_OWNER) continue;
        bad.push(`${file}: ${first}`);
      }
    }
    expect(checked).toBeGreaterThan(50);
    expect(bad).toEqual([]);
  });
});
