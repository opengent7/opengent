import { describe, expect, it } from "vite-plus/test";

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
