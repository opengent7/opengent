import { describe, expect, it } from "vite-plus/test";

// AGENTS.md §4.6 / §5：用户可见文案一律经 t() 取得，不在 JSX 里写死中文或英文。这里检查 JSX 文本节点（> 与 </ 之间、不在
// {} 中的文字）。协议名、快捷键、命令名等两种语言相同的技术名词列在 TECHNICAL 中。
const TECHNICAL = new Set(["Streamable HTTP", "SSE", "⌘K", "kubeconfig"]);

const sources = import.meta.glob<string>(
  ["../**/*.tsx", "!../**/*.test.tsx", "!../components/ui/**"],
  { query: "?raw", import: "default", eager: true },
);

describe("JSX text", () => {
  it("has no hard-coded user-visible text", () => {
    const found: string[] = [];
    for (const [file, source] of Object.entries(sources)) {
      const code = source.replace(/\/\*[\s\S]*?\*\//g, "").replace(/^\s*\/\/.*$/gm, "");
      for (const [, text] of code.matchAll(/>([^<>{}]*[A-Za-z一-鿿][^<>{}]*)<\//g)) {
        const value = text!.trim();
        if (value && !TECHNICAL.has(value)) found.push(`${file}: ${value}`);
      }
    }
    expect(found).toEqual([]);
  });
});
