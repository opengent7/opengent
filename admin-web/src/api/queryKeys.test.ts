import { describe, expect, it } from "vite-plus/test";

// AGENTS.md §4.5：租户数据的 query key 以 tenantKeys.all(tenant) 开头，切换或删除租户时按这个前缀清理缓存；其余数据以固定的
// 根开头。这里检查源码中的 key 字面量与 *Keys 工厂：第一个元素必须是展开（...xxxKeys）或下面的根，不能是裸的租户 ID 等变量。
const ROOTS = new Set(["tenant", "platform", "me", "public", "catalog"]);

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
  it("start with a key factory spread or a known root", () => {
    const bad: string[] = [];
    let checked = 0;
    for (const [file, source] of Object.entries(sources)) {
      for (const first of firstElements(source)) {
        checked++;
        const literal = /^"([^"]+)"$/.exec(first);
        if (first.startsWith("...") || (literal && ROOTS.has(literal[1]!))) continue;
        bad.push(`${file}: ${first}`);
      }
    }
    expect(checked).toBeGreaterThan(50);
    expect(bad).toEqual([]);
  });
});
