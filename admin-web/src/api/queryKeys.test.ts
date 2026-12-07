import { describe, expect, it } from "vite-plus/test";

// 租户 query key 须经 tenantKeys.* 展开，保证切换或删除租户时按前缀清空缓存。
const ROOTS = new Set(["platform", "me", "public", "catalog"]);
const TENANT_ROOT_OWNER = "../features/tenants/api.ts";

const sources = import.meta.glob<string>(
  ["../**/*.{ts,tsx}", "!../**/*.test.{ts,tsx}", "!../routeTree.gen.ts"],
  {
    query: "?raw",
    import: "default",
    eager: true,
  },
);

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
