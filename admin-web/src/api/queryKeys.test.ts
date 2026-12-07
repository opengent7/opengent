import { describe, expect, it } from "vite-plus/test";

// 租户数据的 query key 必须以 tenantKeys.all(tenant) 开头，切换或删除租户时按这个前缀清理缓存；
// 只有 features/tenants/api.ts 可以直接使用裸字面量 "tenant" 根，其余模块必须通过 ...tenantKeys.* 展开。
// 非租户数据以固定的根开头，不能是裸的租户 ID 等变量。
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
