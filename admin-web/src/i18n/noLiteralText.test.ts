import { describe, expect, it } from "vite-plus/test";

import { readRawSources } from "~/test/rawSources";

const TECHNICAL = new Set(["Streamable HTTP", "SSE", "⌘K", "kubeconfig"]);

const sources = readRawSources(import.meta.url, {
  dir: "..",
  extensions: [".tsx"],
  exclude: (rel) => rel.endsWith(".test.tsx") || rel.startsWith("../components/ui/"),
});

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
